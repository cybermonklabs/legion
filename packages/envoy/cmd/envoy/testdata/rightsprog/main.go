// Command rightsprog is the test program of c-help-rights parts (2) to (6) and (8) on a head whose
// commands all need no right: a program on clikit whose note delete declares a person's right.
// It holds the caller's rights in $XDG_STATE_HOME/rightsprog/rights.json, {"rights":[...]}, which
// the tests write as a sign-in would before each call. note delete sends DELETE /notes/NOTE to
// RIGHTSPROG_URL with the bearer RIGHTSPROG_TOKEN and prints the server's refusal.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func main() { os.Exit(newProgram().Run(context.Background(), os.Args[1:])) }

var settings clikit.Settings

func newProgram() *clikit.Program {
	root := &cobra.Command{Use: "rightsprog", Short: "Keep notes"}
	program := &clikit.Program{
		Root: root, Version: "0.0.0-test", Settings: &settings, HeldRights: heldRights,
		Environment: "Environment\n  RIGHTSPROG_URL    The note server.\n  RIGHTSPROG_TOKEN  The bearer.\n  XDG_STATE_HOME    Holds rightsprog/rights.json, the held rights.",
		OutputHelp:  "Output\n  Text.",
	}
	note := &cobra.Command{Use: "note", Short: "Work with notes"}
	root.AddCommand(note)
	for _, leaf := range []struct {
		use, short, source string
		right              clikit.Right
		run                func(*cobra.Command, []string) error
	}{
		{"list", "List notes", "local", clikit.NoRight, listNotes},
		{"view NOTE", "View a note", "local", clikit.NoRight, viewNote},
		{"delete NOTE", "Delete a note", "server", "person", deleteNote},
	} {
		cmd := &cobra.Command{Use: leaf.use, Short: leaf.short, RunE: leaf.run}
		note.AddCommand(cmd)
		var arguments []clikit.Argument
		example := "rightsprog note " + cmd.Name()
		if cmd.Name() != "list" {
			arguments = []clikit.Argument{{Name: "NOTE", Binding: "note", Required: true, Description: "The note."}}
			example += " n1"
		}
		program.Declare(cmd, clikit.Declaration{
			Kind: clikit.Composite, Source: leaf.source, Right: leaf.right, Arguments: arguments,
			Description: leaf.short + ".", Input: "None.", Output: "One line of text.",
			Errors: "The note server refused the call or could not be reached.", Authority: "The bearer RIGHTSPROG_TOKEN.",
			Examples: []clikit.Example{{Command: example, Class: "fake"}},
		})
	}
	return program
}

func heldRights() ([]clikit.Right, bool) {
	dir, ok := settings.Lookup("XDG_STATE_HOME")
	if !ok || dir == "" {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(dir, "rightsprog", "rights.json"))
	if err != nil {
		return nil, false
	}
	var held struct {
		Rights []clikit.Right `json:"rights"`
	}
	if json.Unmarshal(data, &held) != nil {
		return nil, false
	}
	return held.Rights, true
}

func listNotes(cmd *cobra.Command, _ []string) error {
	_, err := fmt.Fprintln(cmd.OutOrStdout(), "n1")
	return err
}

func viewNote(cmd *cobra.Command, args []string) error {
	_, err := fmt.Fprintln(cmd.OutOrStdout(), args[0]+": a note")
	return err
}

func deleteNote(cmd *cobra.Command, args []string) error {
	base, _ := settings.Lookup("RIGHTSPROG_URL")
	token, _ := settings.Lookup("RIGHTSPROG_TOKEN")
	req, err := http.NewRequestWithContext(cmd.Context(), http.MethodDelete, base+"/notes/"+url.PathEscape(args[0]), nil)
	if err != nil || base == "" {
		return clikit.Failure(clikit.Problem{Code: clikit.CodeTransport, Detail: "RIGHTSPROG_URL names no note server."})
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return clikit.Failure(clikit.Problem{Code: clikit.CodeTransport, Detail: "The note server could not be reached."})
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), "Deleted "+args[0])
		return err
	}
	var refusal struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if json.NewDecoder(resp.Body).Decode(&refusal) != nil || refusal.Code == "" {
		refusal.Code, refusal.Detail = "FAILED", "The note server answered "+resp.Status+"."
	}
	return clikit.Failure(clikit.Problem{Code: refusal.Code, Status: resp.StatusCode, Detail: refusal.Detail})
}
