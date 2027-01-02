package main

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// projectMove reads the project's move off the Agent Sandbox runtime. It exits 1 while the project
// still depends on that runtime (a Sandbox listed, or a move unfinished) or a record fails its check,
// so that a script can wait for 0 before the old runtime goes.
func projectMove(c *projectCall) clicmd.Action {
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("operator-token-file"); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		_, answer, ok := c.request(ctx, op, http.MethodGet, api.ProjectMoveRoute, nil)
		if !ok {
			return 1
		}
		var move api.ProjectMoveResponse
		if err := decodeAnswer(answer, &move); err != nil {
			fmt.Fprintf(c.stderr, "%s: read the answer %s served: %v\n", c.name(), redact.URL(op.Base+api.ProjectMoveRoute), err)
			return 1
		}
		show := printProjectMove
		if *c.asJSON {
			show = writeAnswer
		}
		if code := c.printAnswer(op, api.ProjectMoveRoute, answer, show); code != 0 {
			return code
		}
		if len(move.Faults) > 0 || len(move.Depends) > 0 {
			return 1
		}
		return 0
	}
}

func printProjectMove(w io.Writer, answer []byte) error {
	var move api.ProjectMoveResponse
	if err := decodeAnswer(answer, &move); err != nil {
		return err
	}
	for _, rec := range move.Records {
		line := fmt.Sprintf("%s %s", rec.Name, rec.Kind)
		if rec.Issue != "" {
			line += " " + rec.Issue
		}
		line += ": " + rec.Phase
		if rec.Outcome != "" {
			line += ", work " + rec.Outcome
		}
		if rec.Session != "" {
			line += ", conversation " + rec.Session
		}
		if rec.Held != "" {
			line += "; held: " + rec.Held
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	for _, s := range move.Listed {
		if _, err := fmt.Fprintf(w, "listed: the %s Sandbox %s (%s)\n", s.Kind, s.Name, s.UID); err != nil {
			return err
		}
	}
	for _, fault := range move.Faults {
		if _, err := fmt.Fprintln(w, "fault: "+fault); err != nil {
			return err
		}
	}
	for _, why := range move.Depends {
		if _, err := fmt.Fprintln(w, "depends: "+why); err != nil {
			return err
		}
	}
	if len(move.Faults) == 0 && len(move.Depends) == 0 {
		_, err := fmt.Fprintln(w, "the project no longer depends on the Agent Sandbox runtime, and no move record fails its check")
		return err
	}
	return nil
}
