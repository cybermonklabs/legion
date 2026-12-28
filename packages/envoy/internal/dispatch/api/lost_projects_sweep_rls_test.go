package api

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const everyProjectsHolder = "holder-of-every-project@example.com"

// statementHeldRoutes names the mounted rows of the classes, whose hidden rows only their own statements
// withhold from a full member, of reads or of writes. A row that drives leaves out fails, so a route added
// later joins the sweep.
func statementHeldRoutes(t *testing.T, served *server, read bool, driven func(name string) bool, classes ...sightClass) map[string]bool {
	t.Helper()
	routes := map[string]bool{}
	for _, route := range served.routes() {
		if !slices.Contains(classes, route.Sight) || (route.Method == http.MethodGet) != read {
			continue
		}
		name := route.Method + " " + route.Pattern
		if !driven(name) {
			t.Errorf("%s has no drive, so nothing reads its answer to a caller who lost its project", name)
			continue
		}
		routes[name] = true
	}
	if len(routes) == 0 {
		t.Fatal("no driven row is held by its own statements alone")
	}
	return routes
}

func TestNoReadFailsForACallerWhoLostEveryProject(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t)
	served := newAllPublicPair(t, world).request
	drives := maps.Clone(readRowDrives)
	maps.Copy(drives, getWriteDrives)
	routes := statementHeldRoutes(t, served.served, true, func(name string) bool { _, driven := drives[name]; return driven },
		sightUntilPrivate, sightOpenOnly)
	seedExec(t, world.raw, "admit the projects' new holder", `insert into people (email, member_kind) values ($1, 'full')`, everyProjectsHolder)
	var projects []string
	if err := world.raw.Pool.QueryRow(t.Context(), `select array_agg(key order by key) from projects`).Scan(&projects); err != nil {
		t.Fatalf("read the seeded projects: %v", err)
	}
	for _, project := range projects {
		makeProjectPrivateTo(t, world.raw, world.rig.deps.Events, project, everyProjectsHolder)
	}
	answered := 0
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		for _, sender := range []driveSend{world.brokerSend("a session's token", world.writer), personalSend("a person's token", world.personalWriter)} {
			target := world.fill(t, drives[name].target)
			answer := served.serve(t, sender.request(t, target))
			served.awaitWork(t)
			if answer.Code >= http.StatusInternalServerError && answer.Code != drives[name].status {
				t.Errorf("%s by %s answers %d %s", name, sender.who, answer.Code, cutBody(answer.Body.String()))
			}
			if answer.Code < http.StatusMultipleChoices {
				answered++
			}
		}
	}
	if answered == 0 {
		t.Error("no read was answered, so the sweep reached no statement")
	}
	t.Logf("%d reads by two callers, %d of them answered", len(routes), answered)
}

func TestNoWriteFailsForACallerWhoLostItsTarget(t *testing.T) {
	t.Parallel()
	world := newCompatibilityWorld(t, true)
	drives := map[string][]compatibilityDrive{}
	for _, family := range compatibilityDrives(t) {
		for _, drive := range family {
			name := drive.route.Method + " " + drive.route.Pattern
			drives[name] = append(drives[name], drive)
		}
	}
	routes := statementHeldRoutes(t, world.tour.served, false, func(name string) bool { return len(drives[name]) > 0 },
		sightUntilPrivate, sightOpenOnly, sightFiltered)
	seedMember(t, world.tour.database, world.tour.served.deps, everyProjectsHolder, string(model.MemberFull), "")
	reached := 0
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		for _, drive := range drives[name] {
			sent := drive.setup(t, world.tour)
			world.server.awaitWork(t)
			restore := world.loseEveryProject(t)
			answer := world.serve(t, drive.route, sent)
			world.server.awaitWork(t)
			restore()
			if answer.Code >= http.StatusInternalServerError {
				t.Errorf("%s answers %d %s", drive.name, answer.Code, cutBody(answer.Body.String()))
			}
			reached++
		}
	}
	t.Logf("%d writes of %d routes, each with its target hidden just before it was sent", reached, len(routes))
}

// loseEveryProject gives each project of the world to somebody else as a private one, and returns
// the restore that the next drive's setup needs.
func (world *compatibilityWorld) loseEveryProject(t *testing.T) func() {
	t.Helper()
	database := world.tour.database
	var projects, grants string
	if err := database.Pool.QueryRow(t.Context(), `select
		(select jsonb_agg(jsonb_build_object('key', key, 'owner', owner, 'visibility', visibility)) from projects)::text,
		(select coalesce(jsonb_agg(to_jsonb(a)), '[]') from project_access a)::text`).Scan(&projects, &grants); err != nil {
		t.Fatalf("read who holds the projects: %v", err)
	}
	seedExec(t, database, "drop every grant", `delete from project_access`)
	seedExec(t, database, "give every project away", `update projects set owner = $1, visibility = $2`, everyProjectsHolder, model.ProjectPrivate)
	return func() {
		t.Helper()
		seedExec(t, database, "give the projects back", `update projects p set owner = kept.owner, visibility = kept.visibility
			from jsonb_to_recordset($1::jsonb) as kept(key text, owner text, visibility text) where kept.key = p.key`, projects)
		seedExec(t, database, "drop the grants written since", `delete from project_access`)
		seedExec(t, database, "restore every grant", `insert into project_access select g.* from jsonb_populate_recordset(null::project_access, $1::jsonb) g
			join projects p on p.key = g.project_key`, grants)
	}
}
