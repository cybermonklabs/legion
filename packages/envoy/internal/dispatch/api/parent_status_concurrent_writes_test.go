package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
)

// raceIterations is how many fresh trees each case races its two writes over.
const raceIterations = 40

// ruleOneBreaches is each closed issue of ruleProject (listed) with an open issue below it, at any
// depth and through any project, as "A over X".
func ruleOneBreaches(t *testing.T, rig ruleRig) []string {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		with recursive up as (
			select o.key as open_key, o.parent_key as key, 1 as depth
			from issues o where o.status <> 'done' and o.parent_key is not null
			union all
			select up.open_key, i.parent_key, up.depth + 1
			from up join issues i on i.key = up.key
			where i.parent_key is not null and up.depth < 40
		)
		select distinct i.key || ' over ' || up.open_key
		from up join issues i on i.key = up.key
		where i.status = 'done' and i.project_key = $1
		order by 1
	`, ruleProject)
	if err != nil {
		t.Fatalf("read the breaches of rule 1: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan a breach: %v", err)
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the breaches of rule 1: %v", err)
	}
	return out
}

// raceWrites runs each of fns at once, released together by one barrier, and waits for all.
func raceWrites(fns ...func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn()
		}()
	}
	close(start)
	wg.Wait()
}

// raceSend sends write as alice and records an answer that is neither a success nor a 409.
func raceSend(t *testing.T, rig ruleRig, write ruleWrite, codes *raceCodes) {
	response := dispatchRequest(t, rig.handler, write.method, write.path, write.body, "alice")
	key := fmt.Sprintf("%s %s -> %d", write.method, write.path, response.Code)
	if response.Code >= 500 {
		t.Errorf("%s %v: status=%d body=%.300s", write.method, write.path, response.Code, response.Body.String())
	}
	codes.add(key)
}

// raceCodes counts the answers of a case's raced writes.
type raceCodes struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *raceCodes) add(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	c.counts[key]++
}

// TestRuleOneHoldsUnderConcurrentWrites races pairs of writes that could each leave a closed issue
// of a listed project over an open one, over many fresh trees, and checks rule 1 after each race.
// ACME is listed and OTHR is not.
func TestRuleOneHoldsUnderConcurrentWrites(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func(t *testing.T, rig ruleRig, i int) []ruleWrite
	}{
		{"a1 close of P against a create under its closed unlisted child D", func(t *testing.T, rig ruleRig, i int) []ruleWrite {
			p := rig.fileIn(t, ruleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			d := rig.fileIn(t, ruleUnlistedProject, fmt.Sprintf("D %d", i), "done", p)
			return []ruleWrite{
				patchOf(p, map[string]any{"status": "done"}),
				{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleProject, "title": fmt.Sprintf("X %d", i), "parent": d, "force": true}},
			}
		}},
		{"a2 close of P against a move of an open issue under its closed unlisted child D", func(t *testing.T, rig ruleRig, i int) []ruleWrite {
			p := rig.fileIn(t, ruleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			d := rig.fileIn(t, ruleUnlistedProject, fmt.Sprintf("D %d", i), "done", p)
			x := rig.fileIn(t, ruleProject, fmt.Sprintf("X %d", i), "todo", "")
			return []ruleWrite{
				patchOf(p, map[string]any{"status": "done"}),
				patchOf(x, map[string]any{"parent": d}),
			}
		}},
		{"a3 close of P against a create directly under P", func(t *testing.T, rig ruleRig, i int) []ruleWrite {
			p := rig.fileIn(t, ruleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			return []ruleWrite{
				patchOf(p, map[string]any{"status": "done"}),
				{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleProject, "title": fmt.Sprintf("X %d", i), "parent": p, "force": true}},
			}
		}},
		{"a4 close of P against a reopen of E below its closed unlisted child D", func(t *testing.T, rig ruleRig, i int) []ruleWrite {
			p := rig.fileIn(t, ruleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			d := rig.fileIn(t, ruleUnlistedProject, fmt.Sprintf("D %d", i), "in_progress", p)
			e := rig.fileIn(t, ruleProject, fmt.Sprintf("E %d", i), "done", d)
			setIssueStatus(t, rig.handler, d, "done")
			return []ruleWrite{
				patchOf(p, map[string]any{"status": "done"}),
				patchOf(e, map[string]any{"status": "todo"}),
			}
		}},
		{"b1 two reopens under one closed chain", func(t *testing.T, rig ruleRig, i int) []ruleWrite {
			g := rig.fileIn(t, ruleProject, fmt.Sprintf("G %d", i), "in_progress", "")
			p := rig.fileIn(t, ruleProject, fmt.Sprintf("P %d", i), "in_progress", g)
			c1 := rig.fileIn(t, ruleProject, fmt.Sprintf("C1 %d", i), "done", p)
			c2 := rig.fileIn(t, ruleProject, fmt.Sprintf("C2 %d", i), "done", p)
			setIssueStatus(t, rig.handler, p, "done")
			setIssueStatus(t, rig.handler, g, "done")
			return []ruleWrite{
				patchOf(c1, map[string]any{"status": "todo"}),
				patchOf(c2, map[string]any{"status": "todo"}),
			}
		}},
		{"b2 close of P against a reopen of its closed child C", func(t *testing.T, rig ruleRig, i int) []ruleWrite {
			p := rig.fileIn(t, ruleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			c := rig.fileIn(t, ruleProject, fmt.Sprintf("C %d", i), "done", p)
			return []ruleWrite{
				patchOf(p, map[string]any{"status": "done"}),
				patchOf(c, map[string]any{"status": "todo"}),
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newListedRuleRig(t)
			codes := &raceCodes{}
			for i := range raceIterations {
				writes := c.build(t, rig, i)
				fns := make([]func(), 0, len(writes))
				for _, w := range writes {
					fns = append(fns, func() { raceSend(t, rig, w, codes) })
				}
				raceWrites(fns...)
				if breaches := ruleOneBreaches(t, rig); len(breaches) > 0 {
					t.Errorf("iteration %d: rule 1 broken after the race: %v", i, breaches)
				}
			}
			for k, n := range codes.counts {
				t.Logf("answers: %s x%d", k, n)
			}
		})
	}

	// The start-up repair racing a live write. The breach it repairs is put in straight with SQL,
	// as the state before a project is listed. Rule 1 must hold after both, and the repair must
	// answer no error. The close and the move of X take the breach away whatever the repair does;
	// the status write of X keeps it open, so only the repair can mend the breach there, and a
	// repair that skipped P leaves rule 1 broken.
	for _, write := range []string{"close X", "move X out", "move X to in_progress"} {
		t.Run("c1 the repair against "+write, func(t *testing.T) {
			t.Parallel()
			rig := newListedRuleRig(t)
			for i := range raceIterations {
				p := rig.fileIn(t, ruleProject, fmt.Sprintf("P %d", i), "in_progress", "")
				x := rig.fileIn(t, ruleProject, fmt.Sprintf("X %d", i), "todo", p)
				if _, err := rig.database.Pool.Exec(context.Background(),
					`update issues set status = 'done', closed_at = now() where key = $1`, p); err != nil {
					t.Fatalf("close %s straight in the database: %v", p, err)
				}
				var w ruleWrite
				switch write {
				case "close X":
					w = patchOf(x, map[string]any{"status": "done"})
				case "move X out":
					w = patchOf(x, map[string]any{"parent": nil})
				default:
					w = patchOf(x, map[string]any{"status": "in_progress"})
				}
				var repairErr error
				codes := &raceCodes{}
				raceWrites(
					func() { repairErr = repairAtBoot(context.Background(), rig.deps, []string{ruleProject}) },
					func() { raceSend(t, rig, w, codes) },
				)
				if repairErr != nil {
					t.Errorf("iteration %d: the repair answered %v, want no error", i, repairErr)
				}
				if breaches := ruleOneBreaches(t, rig); len(breaches) > 0 {
					t.Errorf("iteration %d: rule 1 broken after the race: %v", i, breaches)
				}
			}
		})
	}
}
