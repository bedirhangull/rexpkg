package gitsrc

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bedirhangull/rexpkg/internal/registry"
)

// Limits on a release archive, so a wrong or hostile one can't fill the disk.
const (
	maxArchive  = 256 << 20
	maxUnpacked = 1 << 30
	maxEntries  = 20000
)

// Platform is the operating system and processor a release asset is picked
// for. Tests set it.
var Platform = func() (string, string) { return runtime.GOOS, runtime.GOARCH }

// FetchRelease downloads one release archive of a GitHub repository, checks
// it against the release's checksum file, and unpacks it. tag "" means the
// latest release. The archive is never run.
func (f Fetcher) FetchRelease(repo string, rel registry.Release, tag string) (*Checkout, error) {
	base := repo
	if f.ReleaseURL != nil {
		base = f.ReleaseURL(repo)
	}
	client := &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if strings.HasSuffix(via[0].URL.Path, "/releases/latest") {
				return http.ErrUseLastResponse
			}
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}

	if tag == "" {
		t, err := latestTag(client, base)
		if err != nil {
			return nil, err
		}
		tag = t
	}
	goos, goarch := Platform()
	asset := strings.NewReplacer(
		"{tag}", tag, "{version}", strings.TrimPrefix(tag, "v"), "{os}", goos, "{arch}", goarch,
	).Replace(rel.Asset)
	if asset != path.Base(asset) || strings.ContainsAny(tag, "/\\") {
		return nil, fmt.Errorf("release %q doesn't give a usable file name", tag)
	}
	download := base + "/releases/download/" + url.PathEscape(tag) + "/"

	root, err := os.MkdirTemp("", "rexpkg-")
	if err != nil {
		return nil, err
	}
	c := &Checkout{Dir: filepath.Join(root, "release"), root: root, Tag: tag}
	archive := filepath.Join(root, "archive")
	digest, err := fetchFile(client, download+url.PathEscape(asset), archive, maxArchive)
	if errors.Is(err, errNotFound) {
		c.Close()
		return nil, fmt.Errorf("release %s has no build for this machine (%s/%s): it would be %s", tag, goos, goarch, asset)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	c.Digest = digest

	if rel.Checksums != "" {
		sums := filepath.Join(root, "checksums")
		if _, err := fetchFile(client, download+url.PathEscape(rel.Checksums), sums, 1<<20); err != nil {
			c.Close()
			return nil, fmt.Errorf("release %s: %s: %w", tag, rel.Checksums, err)
		}
		want, err := checksumFor(sums, asset)
		if err != nil {
			c.Close()
			return nil, fmt.Errorf("release %s: %w", tag, err)
		}
		if !strings.EqualFold(want, digest) {
			c.Close()
			return nil, fmt.Errorf("release %s: %s doesn't match its checksum in %s, so rexpkg didn't unpack it", tag, asset, rel.Checksums)
		}
	}

	if err := unpack(archive, c.Dir, rel.Strip); err != nil {
		c.Close()
		return nil, fmt.Errorf("release %s: %s: %w", tag, asset, err)
	}
	return c, nil
}

// latestTag asks GitHub where /releases/latest leads, which needs no API
// token and has no hourly limit.
func latestTag(client *http.Client, base string) (string, error) {
	resp, err := client.Get(base + "/releases/latest")
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	_, tag, ok := strings.Cut(loc, "/releases/tag/")
	if resp.StatusCode < 300 || resp.StatusCode >= 400 || !ok || tag == "" {
		return "", errors.New("it has no release to install from yet")
	}
	if t, err := url.PathUnescape(tag); err == nil {
		tag = t
	}
	return tag, nil
}

var errNotFound = errors.New("not found")

// fetchFile downloads url to path and returns the file's SHA-256.
func fetchFile(client *http.Client, from, to string, limit int64) (string, error) {
	resp, err := client.Get(from)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", from, resp.Status)
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, sum), io.LimitReader(resp.Body, limit+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("%s is larger than %d MB", path.Base(from), limit>>20)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// checksumFor finds a file's SHA-256 in a checksum list as sha256sum and
// shasum write it: the hash, then the name, which may start with a *.
func checksumFor(list, name string) (string, error) {
	data, err := os.ReadFile(list)
	if err != nil {
		return "", err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name && len(fields[0]) == 64 {
			return fields[0], nil
		}
	}
	return "", fmt.Errorf("its checksum file has no line for %s", name)
}

// unpack extracts a .tar.gz into dest, dropping strip leading folders from
// each path. It writes only regular files and folders, and only inside dest.
func unpack(archive, dest string, strip int) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return errors.New("it isn't a .tar.gz archive")
	}
	defer gz.Close()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}

	tr := tar.NewReader(gz)
	var total int64
	for entries := 0; ; entries++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("the archive is damaged: %w", err)
		}
		if entries >= maxEntries {
			return errors.New("the archive holds too many files")
		}
		name := path.Clean(strings.ReplaceAll(h.Name, `\`, "/"))
		parts := strings.Split(name, "/")
		if path.IsAbs(name) || parts[0] == ".." {
			return fmt.Errorf("the archive holds %s, which is outside it", h.Name)
		}
		if len(parts) <= strip {
			continue
		}
		rel := path.Join(parts[strip:]...)
		target := filepath.Join(dest, filepath.FromSlash(rel))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if h.Size < 0 || total > maxUnpacked {
				return errors.New("the archive unpacks to more than 1 GB")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, io.LimitReader(tr, h.Size))
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		default:
			// Links and devices are left out, as Stage leaves them out of a clone.
		}
	}
	return nil
}
