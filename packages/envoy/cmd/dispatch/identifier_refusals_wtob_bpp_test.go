package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The entries of the W-to-B list for main's tip 298a7f84cee49e726c8f0e7f85faaa7d3b083517 (B''),
// WB-67, WB-68 and WB-71 to WB-78. Each cite "at 298a7f84" is a line of that commit.

// ---- WB-67: B'' records each GitHub rate limit's shared end, its write count and its revision ----

// wtobWB67Columns are the columns c5102ba74b (#12170) adds to github_rate_limits, which W's lacks
// (store/migrations/20261222194400_github_rate_limits_shared_until.up.sql at 298a7f84).
var wtobWB67Columns = []string{"shared_until", "shared_until_writes", "revision"}

// wtobWB67Row takes WB-67's columns out of B's images of a github_rate_limits row of a window,
// where W's images lack them, held to wtobWB67Write.
func wtobWB67Row(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	for _, name := range []string{"before", "after"} {
		image, _ := l[name].(map[string]any)
		for _, column := range wtobWB67Columns {
			if _, wHas := image[column]; wHas {
				return nil, nil, false, fmt.Errorf("W's github_rate_limits row holds %s, a column W's schema lacks", column)
			}
		}
	}
	before, _ := r["before"].(map[string]any)
	after, _ := r["after"].(map[string]any)
	if err := wtobWB67Write(before, after); err != nil {
		return nil, nil, false, err
	}
	o := maps.Clone(r)
	for name, image := range map[string]map[string]any{"before": before, "after": after} {
		if image != nil {
			o[name] = wtobWithout(image, wtobWB67Columns...)
		}
	}
	return left, o, false, nil
}

// wtobWB67Write holds B's images of a github_rate_limits row to Record, which writes a limit a REST
// call meets that is not a primary one (githubapp/ratelimit/ratelimit.go:161-168 at 298a7f84), and
// to the trigger that gives every write a new revision from the table's sequence
// (github_rate_limits_write, in the migration). A row the window inserted holds no shared_until, one
// write and a positive revision. A row it updated holds one write more than before, the window's
// one Record, and a revision above its before's; its shared_until is the later of the before's
// shared end (its shared_until, or its until where it had none) and the limit's end, which is the
// after until where that moved, and the after until where the row had no shared end before.
func wtobWB67Write(before, after map[string]any) error {
	for _, image := range []map[string]any{before, after} {
		for _, column := range wtobWB67Columns {
			if _, has := image[column]; image != nil && !has {
				return fmt.Errorf("B's github_rate_limits row lacks %s, a column B's schema adds", column)
			}
		}
	}
	if after == nil {
		return nil
	}
	revision, ok := wtobFxInt(after["revision"])
	if !ok || revision <= 0 {
		return fmt.Errorf("B's github_rate_limits revision %s is no positive integer, which the table's sequence gives every write", wtobFxShownJSON(after["revision"]))
	}
	writes, written := wtobFxInt(after["shared_until_writes"])
	if before == nil {
		if after["shared_until"] != nil {
			return fmt.Errorf("B's github_rate_limits row the window inserted holds shared_until %s, where Record inserts none", wtobFxShownJSON(after["shared_until"]))
		}
		if !written || writes != 1 {
			return fmt.Errorf("B's github_rate_limits row the window inserted holds shared_until_writes %s, where Record inserts 1", wtobFxShownJSON(after["shared_until_writes"]))
		}
		return nil
	}
	if was, ok := wtobFxInt(before["revision"]); ok && revision <= was {
		return fmt.Errorf("B's github_rate_limits revision %d is not above its before's %d, where every write takes the sequence's next", revision, was)
	}
	prior, _ := wtobFxInt(before["shared_until_writes"])
	if !written || writes != prior+1 {
		return fmt.Errorf("B's github_rate_limits shared_until_writes %s is not one more than its before's %s, the window's one Record",
			wtobFxShownJSON(after["shared_until_writes"]), wtobFxShownJSON(before["shared_until_writes"]))
	}
	until, uok := wtobFxTime(after["until"])
	priorUntil, pok := wtobFxTime(before["until"])
	shared, sok := wtobFxTime(after["shared_until"])
	if !uok || !pok || !sok {
		return fmt.Errorf("B's github_rate_limits until %s, its before's %s or shared_until %s is no time",
			wtobFxShownJSON(after["until"]), wtobFxShownJSON(before["until"]), wtobFxShownJSON(after["shared_until"]))
	}
	end := priorUntil
	if before["shared_until"] != nil {
		if end, ok = wtobFxTime(before["shared_until"]); !ok {
			return fmt.Errorf("B's github_rate_limits before shared_until %s is no time", wtobFxShownJSON(before["shared_until"]))
		}
	}
	later := func(a, b time.Time) time.Time {
		if b.After(a) {
			return b
		}
		return a
	}
	switch {
	case until.After(priorUntil) || before["shared_until"] == nil:
		if want := later(end, until); !shared.Equal(want) {
			return fmt.Errorf("B's github_rate_limits shared_until %s is not %s, the later of its before's shared end and the limit's end", wtobFxText(after["shared_until"]), want.Format(time.RFC3339Nano))
		}
	case shared.Before(end) || shared.After(later(end, until)):
		return fmt.Errorf("B's github_rate_limits shared_until %s is outside its before's shared end %s to its until %s", wtobFxText(after["shared_until"]), end.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	}
	return nil
}

// wtobWB67Stamped is whether rows hold a row whose images carry one of WB-67's columns.
func wtobWB67Stamped(rows []r4TableRow) bool {
	return slices.ContainsFunc(rows, func(row r4TableRow) bool {
		for _, name := range []string{"before", "after"} {
			image := wtobFxImage(row, name)
			if slices.ContainsFunc(wtobWB67Columns, func(column string) bool { _, has := image[column]; return has }) {
				return true
			}
		}
		return false
	})
}

// wtobWB67Answer permits B's columns of WB-67 in a window's github_rate_limits rows (wtobWB67Row).
func wtobWB67Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if _, b, ok := wtobFxObserved(c); ok && wtobWB67Stamped(b.Tables["github_rate_limits"]) {
		out.Paths = append(out.Paths, wtobFxPath("WB-67", "table:github_rate_limits[*]", wtobWB67Row))
	}
	return nil
}

// wtobWB67Observation permits the same in an R4 observation's own github_rate_limits rows.
func wtobWB67Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if wtobWB67Stamped(c.B.Tables["github_rate_limits"]) {
		out.Paths = append(out.Paths, wtobFxPath("WB-67", "table:github_rate_limits[*]", wtobWB67Row))
	}
	return nil
}

// ---- WB-68: B'' token answers carry projects ----

// wtobWB68Mint is the projects a mint's body names, sorted and each once, as tokenProjects gives
// them to the token, and [] for a body that names none (api/agent_tokens.go:434-438 at 298a7f84).
func wtobWB68Mint(c *identifierWToBCase) []any {
	var body struct {
		Projects []string `json:"projects"`
	}
	_ = json.Unmarshal(c.Request.Body, &body)
	out := []any{}
	for _, project := range slices.Compact(slices.Sorted(slices.Values(body.Projects))) {
		out = append(out, project)
	}
	return out
}

// wtobWB68Body takes projects out of each token of B's agent-token answer, an object with a prefix,
// where W's object at the same place lacks it: every token answer is a model.AgentToken, which
// carries projects with no omitempty (model/model.go:472-482 at 298a7f84), read from
// agent_tokens.projects, and [] for a read-only token (agentTokenColumns, agentReadTokenColumns,
// api/agent_tokens.go:37-38). The root of a mint's answer lists mint, the mint body's projects; every
// other token lists none, since no mint of the case's names any.
func wtobWB68Body(mint []any) func(left, right any) (any, any, bool, error) {
	var strip func(l, r any, root bool) (any, error)
	strip = func(l, r any, root bool) (any, error) {
		switch rv := r.(type) {
		case map[string]any:
			lv, _ := l.(map[string]any)
			if lv == nil {
				return r, nil
			}
			o := maps.Clone(rv)
			if projects, bHas := rv["projects"]; bHas && rv["prefix"] != nil {
				if _, wHas := lv["projects"]; wHas {
					return nil, errors.New("W's token carries projects, which W's answers never carry")
				}
				want, from := []any{}, "the case's mints name none"
				if root && mint != nil {
					want, from = mint, "its mint's body names "+wtobFxShownJSON(mint)
				}
				if !jsonEqualExact(projects, want) {
					return nil, fmt.Errorf("B's token lists projects %s, where %s", wtobFxShownJSON(projects), from)
				}
				delete(o, "projects")
			}
			for _, k := range slices.Sorted(maps.Keys(o)) {
				le, ok := lv[k]
				if !ok {
					continue
				}
				e, err := strip(le, o[k], false)
				if err != nil {
					return nil, err
				}
				o[k] = e
			}
			return o, nil
		case []any:
			la, _ := l.([]any)
			if len(la) != len(rv) {
				return r, nil
			}
			o := make([]any, len(rv))
			for i := range rv {
				e, err := strip(la[i], rv[i], false)
				if err != nil {
					return nil, err
				}
				o[i] = e
			}
			return o, nil
		}
		return r, nil
	}
	return func(left, right any) (any, any, bool, error) {
		o, err := strip(left, right, true)
		if err != nil {
			return nil, nil, false, err
		}
		return left, o, false, nil
	}
}

// wtobWB68Answer permits B's projects in its agent-token answers (wtobWB68Body), on WB-55's routes.
func wtobWB68Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobWB55Route(c.Request.Pattern) || !wtobFxSucceeded(c.B) || len(c.B.Body) == 0 {
		return nil
	}
	var mint []any
	if strings.EqualFold(c.Request.Method, http.MethodPost) && slices.Contains(wtobWB55Prefixes, c.Request.Pattern) {
		mint = wtobWB68Mint(c)
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-68", "$", wtobWB68Body(mint)))
	return nil
}

func wtobWB68Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }
