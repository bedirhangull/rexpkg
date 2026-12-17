package gitsrc

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Arrange copies a plugin into dest the way a registry recipe lays it out.
// files maps a path in the checkout to where it goes in dest; when it is
// empty, everything is copied as it is. Like Stage, it copies only regular
// files and returns the paths it left out.
func Arrange(c *Checkout, files map[string]string, dest string) ([]string, error) {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	var skipped []string
	if len(files) == 0 {
		s, err := copyTree(c.Dir, dest)
		if err != nil {
			return nil, err
		}
		skipped = s
	}

	// In a fixed order, so the same recipe fails the same way every time.
	froms := make([]string, 0, len(files))
	for from := range files {
		froms = append(froms, from)
	}
	sort.Strings(froms)
	for _, from := range froms {
		src := filepath.Join(c.Dir, filepath.FromSlash(from))
		to := filepath.Join(dest, filepath.FromSlash(files[from]))
		st, err := os.Lstat(src)
		if err != nil {
			return nil, fmt.Errorf("it has no %s, which its recipe copies: the plugin changed and the recipe needs updating", from)
		}
		if !inside(c.Dir, src) {
			return nil, fmt.Errorf("%s leads outside the plugin", from)
		}
		switch {
		case st.IsDir():
			s, err := copyTree(src, to)
			if err != nil {
				return nil, clash(err, files[from])
			}
			for _, name := range s {
				skipped = append(skipped, from+"/"+name)
			}
		case st.Mode().IsRegular():
			if err := copyFile(src, to); err != nil {
				return nil, clash(err, files[from])
			}
		default:
			return nil, fmt.Errorf("%s is neither a file nor a folder", from)
		}
	}
	if err := copyLicense(c.Dir, dest); err != nil {
		return nil, err
	}
	return skipped, nil
}

// clash explains the one way a copy fails that is the recipe's fault.
func clash(err error, to string) error {
	if os.IsExist(err) {
		return fmt.Errorf("its recipe copies two things to %s", to)
	}
	return err
}
