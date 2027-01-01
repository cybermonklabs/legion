//go:build twobuild

package main

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	componentTimesProject = "ARC"
	componentTimesRepo    = "acme/arch"
	componentTimesOther   = "acme/infra"
)

type componentTimes struct{ made, changed time.Time }

func (b *twoBuilds) componentTimes(t *testing.T, p *dispatchProcess, ids ...string) map[string]componentTimes {
	t.Helper()
	read := map[string]componentTimes{}
	for _, id := range ids {
		var answer struct {
			Node struct {
				MadeAt    *time.Time `json:"made_at"`
				ChangedAt *time.Time `json:"changed_at"`
			} `json:"node"`
		}
		getJSON(t, p, "/api/v1/references?to="+url.QueryEscape("dispatch://"+componentTimesProject+"/component/"+id), &answer)
		if answer.Node.MadeAt == nil || answer.Node.ChangedAt == nil {
			t.Fatalf("the %s reads component %s made at %v and changed at %v, want both times", b.buildName(p), id, answer.Node.MadeAt, answer.Node.ChangedAt)
		}
		read[id] = componentTimes{answer.Node.MadeAt.UTC(), answer.Node.ChangedAt.UTC()}
	}
	return read
}

func (b *twoBuilds) requireComponentTimes(t *testing.T, when string, want map[string]componentTimes, readers ...*dispatchProcess) {
	t.Helper()
	for _, reader := range readers {
		if got := b.componentTimes(t, reader, slices.Sorted(maps.Keys(want))...); !maps.Equal(got, want) {
			t.Fatalf("%s, the %s reads the component times %v, want %v", when, b.buildName(reader), got, want)
		}
	}
}

func componentSourcePath(repo string) string {
	return "/api/v1/projects/" + componentTimesProject + "/architecture-sources/" + repo
}

func importComponents(t *testing.T, p *dispatchProcess, repo, commit string) {
	t.Helper()
	answer := p.call(t, http.MethodPost, componentSourcePath(repo)+"/sync", "", http.StatusOK)
	if !strings.Contains(string(answer), `"last_commit":"`+commit+`"`) || !strings.Contains(string(answer), `"last_error":null`) {
		t.Fatalf("the import of %s answered %s, want commit %s and no error", repo, answer, commit)
	}
}

func addComponentSource(t *testing.T, p *dispatchProcess, repo string) {
	t.Helper()
	p.call(t, http.MethodPut, componentSourcePath(repo), jsonBody(t, map[string]string{"branch": "main"}), http.StatusOK)
}

func TestComponentTimesMoveBetweenTheBuildsThatImportAndRemoveThem(t *testing.T) {
	t.Parallel()
	for _, earlier := range []struct {
		name string
		open func(*testing.T) previousBuild
	}{{"previous-release", openPreviousBuild}, {"rollback-floor", openRollbackFloorBuild}} {
		t.Run(earlier.name, func(t *testing.T) {
			dispatchSlots.reserve(t, 2)
			arch := func(web string) map[string]string {
				return map[string]string{
					"platform.md": "---\ntitle: Platform\n---\nThe platform.\n",
					"web.md":      "---\ntitle: Web\nparent: platform\ndepends_on: {platform: build}\n---\n" + web + "\n",
				}
			}
			commits := map[string]map[string]string{}
			commit := func(files map[string]string) string {
				sha := strings.Repeat(string("123456789abcdef"[len(commits)]), 40)
				commits[sha] = files
				return sha
			}
			first, same, sameAgain := commit(arch("The web.")), commit(arch("The web.")), commit(arch("The web."))
			byCurrent, byPrevious := commit(arch("The web, as this build read it.")), commit(arch("The web, as the earlier build read it."))
			infra := commit(map[string]string{"queue.md": "---\ntitle: Queue\n---\nThe queue.\n"})
			github := githubtest.ServeArchitecture(t, first, commits)
			github.MoveHeadOf(componentTimesOther, infra)
			env := githubAppEnv(t, github.URL)

			b := unmigratedPair(t, earlier.open(t))
			release := openPreviousBuild(t)
			finishLaneMigrate(t, startLaneMigrate(t, release.executable(), b.databaseURL(t), release.path("web"), nil), 0)
			previous := b.startPrevious(t, env)
			previous.createProject(t, componentTimesProject, "Component times")
			addComponentSource(t, previous, componentTimesRepo)
			importComponents(t, previous, componentTimesRepo, first)
			addComponentSource(t, previous, componentTimesOther)
			importComponents(t, previous, componentTimesOther, infra)
			want := b.componentTimes(t, previous, "platform", "queue", "web")

			b.migrateLane(t, b.executable)
			current := b.startCurrent(t, env)
			both := []*dispatchProcess{previous, current}
			b.requireComponentTimes(t, "after the migration", want, both...)

			for _, step := range []struct {
				importer *dispatchProcess
				commit   string
				changes  bool
			}{{current, same, false}, {previous, sameAgain, false}, {current, byCurrent, true}, {previous, byPrevious, true}} {
				when := "after the " + b.buildName(step.importer) + " imported " + step.commit[:7]
				github.MoveHead(step.commit)
				importComponents(t, step.importer, componentTimesRepo, step.commit)
				if step.changes {
					web := b.componentTimes(t, step.importer, "web")["web"]
					if web.made != want["web"].made || !web.changed.After(want["web"].changed) {
						t.Fatalf("%s, web has the times %v, want it made at %v and changed after %v", when, web, want["web"].made, want["web"].changed)
					}
					want["web"] = web
				}
				b.requireComponentTimes(t, when, want, both...)
			}

			for _, turn := range []struct{ remover, adder *dispatchProcess }{{previous, previous}, {previous, current}, {current, current}, {current, previous}} {
				when := "after the " + b.buildName(turn.remover) + " removed the source"
				turn.remover.call(t, http.MethodDelete, componentSourcePath(componentTimesRepo), "", http.StatusNoContent)
				if left := migrateRead[[]string](t, b.database, `
					select array_agg(held order by held) from (
						select 'components ' || id as held from components where project_key = '`+componentTimesProject+`'
						union all select 'component_facts ' || id from component_facts where project_key = '`+componentTimesProject+`') both_tables`,
				); !slices.Equal(left, []string{"component_facts queue", "components queue"}) {
					t.Fatalf("%s, the two tables hold %q, want the other source's queue alone", when, left)
				}
				b.requireComponentTimes(t, when, map[string]componentTimes{"queue": want["queue"]}, both...)

				when = "after the " + b.buildName(turn.adder) + " added the source again, which the " + b.buildName(turn.remover) + " removed"
				addComponentSource(t, turn.adder, componentTimesRepo)
				importComponents(t, turn.adder, componentTimesRepo, byPrevious)
				before := want["web"].changed
				for id, held := range b.componentTimes(t, turn.adder, "platform", "web") {
					if !held.made.After(before) || held.changed != held.made {
						t.Fatalf("%s, %s has the times %v, want it made and changed at one time after %v", when, id, held, before)
					}
					want[id] = held
				}
				b.requireComponentTimes(t, when, want, both...)
			}

			stop(t, previous, current)
			previous = b.startPrevious(t, env)
			b.requireComponentTimes(t, "alone again", want, previous)
		})
	}
}
