package filetool

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

func (rev revisions) write(a writeArgs) error {
	targets, unlock, err := rev.lockChanges(map[string]bool{a.Path: true})
	if err != nil {
		return err
	}
	defer unlock()
	t := targets[a.Path]
	state, _, err := snapshot(t, false)
	if err != nil {
		return err
	}
	if err := rev.check(t, state, true); err != nil {
		return err
	}
	return rev.publishChanges([]fileChange{{target: t, before: state, mode: state, text: *a.Content, whole: true}})
}

func (rev revisions) edit(a editArgs, out io.Writer) error {
	old, repl := *a.OldString, *a.NewString
	if old == "" {
		return errors.New("old_string is empty")
	}
	if old == repl {
		return errors.New("old_string and new_string are the same")
	}
	targets, unlock, err := rev.lockChanges(map[string]bool{a.Path: false})
	if err != nil {
		return err
	}
	defer unlock()
	t := targets[a.Path]
	state, text, err := snapshot(t, true)
	if err != nil {
		return err
	}
	if err := rev.check(t, state, false); err != nil {
		return err
	}
	if state.info == nil {
		return fmt.Errorf("%q does not exist", t.name)
	}
	n := strings.Count(text, old)
	if n == 0 && strings.Contains(old, "\n") && !strings.Contains(old, "\r") && !strings.Contains(repl, "\r") {
		old = strings.ReplaceAll(old, "\n", "\r\n")
		repl = strings.ReplaceAll(repl, "\n", "\r\n")
		n = strings.Count(text, old)
	}
	switch {
	case n == 0:
		return fmt.Errorf("old_string is not in %s", a.Path)
	case n > 1 && !a.ReplaceAll:
		return fmt.Errorf("old_string occurs %d times in %s: give more of its context, or set replace_all", n, a.Path)
	}
	change := fileChange{target: t, before: state, mode: state, text: strings.ReplaceAll(text, old, repl)}
	if err := rev.publishChanges([]fileChange{change}); err != nil {
		return err
	}
	fmt.Fprintf(out, "replaced %d occurrence%s in %s\n", n, plural(n), a.Path)
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
