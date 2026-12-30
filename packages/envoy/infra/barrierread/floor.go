package barrierread

import (
	"context"
	"fmt"
	"regexp"
)

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func checkRenderFloor(ctx context.Context, rel Release, floor string) error {
	if floor == "" {
		return &Refusal{Rule: RuleNoRenderFloor,
			message: "no render floor: --render-floor names the full commit of main that the render release must be at, or after"}
	}
	if !fullCommit.MatchString(floor) {
		return &Refusal{Rule: RuleFloorNotFullCommit, Commits: []string{floor},
			message: fmt.Sprintf("the render floor %q is no full commit: it names 40 lower-case hex digits, never a branch or a tag", floor)}
	}
	switch status, err := rel.Compare(ctx, floor, "main"); {
	case err != nil:
		return &Refusal{Rule: RuleUnreadable, Commits: []string{floor}, Err: err,
			message: fmt.Sprintf("cannot compare the render floor %s with main: %v", floor, err)}
	case status != Ahead && status != Identical:
		return &Refusal{Rule: RuleFloorOffMain, Commits: []string{floor}, Compared: status,
			message: fmt.Sprintf("the render floor %s is no commit of main: main is %s it", floor, describe(status))}
	}
	return nil
}

func renderAtOrAfterFloor(ctx context.Context, rel Release, floor, commit, tag string) error {
	status, err := rel.Compare(ctx, floor, commit)
	if err != nil {
		return &Refusal{Rule: RuleUnreadable, Object: tag, Commits: []string{commit}, Err: err,
			message: fmt.Sprintf("cannot compare the render release %s at %s with the render floor %s: %v", tag, commit, floor, err)}
	}
	if status != Ahead && status != Identical {
		return &Refusal{Rule: RuleRenderReleaseBeforeFloor, Object: tag, Commits: []string{commit}, Compared: status,
			message: fmt.Sprintf("the render release %s at %s is %s the render floor %s", tag, commit, describe(status), floor)}
	}
	return nil
}

func describe(status CompareStatus) string {
	switch status {
	case Behind:
		return "behind"
	case Diverged:
		return "diverged from"
	}
	return fmt.Sprintf("compared as %q with", status)
}
