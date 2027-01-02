package filetool

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolargs"
)

const (
	Read       = "read"
	Write      = "write"
	Edit       = "edit"
	ApplyPatch = "apply_patch"
)

func Check(name string, args json.RawMessage) error {
	switch name {
	case Read:
		_, err := toolargs.Decode[readArgs](args)
		return err
	case Write:
		_, err := toolargs.Decode[writeArgs](args)
		return err
	case Edit:
		_, err := toolargs.Decode[editArgs](args)
		return err
	case ApplyPatch:
		a, err := toolargs.Decode[patchArgs](args)
		if err != nil {
			return err
		}
		_, err = parsePatch(a.Input)
		return err
	}
	return fmt.Errorf("no file tool %q", name)
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

func (a readArgs) Missing() string {
	if a.Path == "" {
		return "path"
	}
	return ""
}

type writeArgs struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

func (a writeArgs) Missing() string {
	switch {
	case a.Path == "":
		return "path"
	case a.Content == nil:
		return "content"
	}
	return ""
}

type editArgs struct {
	Path       string  `json:"path"`
	OldString  *string `json:"old_string"`
	NewString  *string `json:"new_string"`
	ReplaceAll bool    `json:"replace_all"`
}

func (a editArgs) Missing() string {
	switch {
	case a.Path == "":
		return "path"
	case a.OldString == nil:
		return "old_string"
	case a.NewString == nil:
		return "new_string"
	}
	return ""
}

type patchArgs struct {
	Input string `json:"input"`
}

func (a patchArgs) Missing() string {
	if a.Input == "" {
		return "input"
	}
	return ""
}

func Main(name, receipt string, reply int64, state, stages *os.Root, stdin io.Reader, stdout io.Writer) int {
	args, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintf(stdout, "%s: read the arguments: %v\n", name, err)
		return 1
	}
	rev, err := newRevisions(state, stages, receipt, reply)
	if err != nil {
		fmt.Fprintf(stdout, "%s: open session file state: %v\n", name, err)
		return 1
	}
	defer rev.cache.Close()
	if err := rev.run(name, args, stdout); err != nil {
		fmt.Fprintf(stdout, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

func (rev revisions) run(name string, args json.RawMessage, out io.Writer) error {
	switch name {
	case Read:
		a, err := toolargs.Decode[readArgs](args)
		if err != nil {
			return err
		}
		return rev.read(a, out)
	case Write:
		a, err := toolargs.Decode[writeArgs](args)
		if err != nil {
			return err
		}
		if err := rev.write(a); err != nil {
			return err
		}
		fmt.Fprintf(out, "wrote %d bytes to %s\n", len(*a.Content), a.Path)
		return nil
	case Edit:
		a, err := toolargs.Decode[editArgs](args)
		if err != nil {
			return err
		}
		return rev.edit(a, out)
	case ApplyPatch:
		a, err := toolargs.Decode[patchArgs](args)
		if err != nil {
			return err
		}
		return rev.applyPatch(a.Input, out)
	}
	return fmt.Errorf("no file tool %q", name)
}
