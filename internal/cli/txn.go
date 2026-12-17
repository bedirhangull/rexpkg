package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/bedirhangull/rexpkg/internal/store"
)

// txn records every file write and folder move of one change, so a change
// that fails its check can be put back exactly as it was.
type txn struct {
	saved map[string][]byte // original content; nil when the file didn't exist
	order []string
	moves []move // applied, undone in reverse
	trash []string
	links []string // symlinks this change made, removed when it is undone
	temps []string // removed whether the change is kept or not
	done  bool
}

type move struct{ from, to string }

func newTxn() *txn { return &txn{saved: map[string][]byte{}} }

func (t *txn) save(path string) error {
	if _, ok := t.saved[path]; ok {
		return nil
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		t.saved[path] = nil
	case err != nil:
		return err
	default:
		t.saved[path] = data
	}
	t.order = append(t.order, path)
	return nil
}

func (t *txn) write(path string, data []byte) error {
	if err := t.save(path); err != nil {
		return err
	}
	return store.WriteFileAtomic(path, data, 0o644)
}

func (t *txn) move(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	t.moves = append(t.moves, move{from, to})
	return nil
}

// moveAway moves path aside. It is deleted when the change is kept and put
// back when it isn't.
func (t *txn) moveAway(path string) error {
	aside := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".rexpkg-old")
	os.RemoveAll(aside)
	if err := t.move(path, aside); err != nil {
		return err
	}
	t.trash = append(t.trash, aside)
	return nil
}

// symlink makes path a link to target, or leaves it when it already is one.
func (t *txn) symlink(target, path string) error {
	if to, err := os.Readlink(path); err == nil && to == target {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.Symlink(target, path); err != nil {
		return err
	}
	t.links = append(t.links, path)
	return nil
}

func (t *txn) removeAlways(path string) { t.temps = append(t.temps, path) }

// rollback undoes every move and write, newest first.
func (t *txn) rollback() {
	if t.done {
		return
	}
	t.done = true
	for _, path := range t.links {
		os.Remove(path)
	}
	for i := len(t.moves) - 1; i >= 0; i-- {
		m := t.moves[i]
		os.RemoveAll(m.from)
		os.Rename(m.to, m.from)
	}
	for i := len(t.order) - 1; i >= 0; i-- {
		path := t.order[i]
		if data := t.saved[path]; data == nil {
			os.Remove(path)
		} else {
			store.WriteFileAtomic(path, data, 0o644)
		}
	}
}

// fail rolls back and returns err.
func (t *txn) fail(err error) error {
	t.rollback()
	return err
}

// commit keeps the change.
func (t *txn) commit() {
	if t.done {
		return
	}
	t.done = true
	for _, p := range t.trash {
		os.RemoveAll(p)
	}
}

// cleanup rolls back a change that was neither kept nor undone, and removes
// temporary folders.
func (t *txn) cleanup() {
	t.rollback()
	for _, p := range t.temps {
		os.RemoveAll(p)
	}
}
