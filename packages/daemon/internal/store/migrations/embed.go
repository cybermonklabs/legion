// Package migrations carries the daemon's schema as SQL embedded in the binary,
// so a daemon can migrate a database with nothing but itself. Migrations are
// forward-only: each is applied once, in version order, and never reversed.
//
// A migration's file is named <version>_<slug>.up.sql, and its version is the
// leading digits read as an integer. The numbered versions are the sequence the
// daemon grew up with; each of those files keeps the number it landed with.
// Every migration added since is named for the UTC moment its author created
// it, 14 digits YYYYMMDDHHMMSS (date -u +%Y%m%d%H%M%S), so two branches open at
// the same time cannot both claim one version the way two branches each taking
// the next number did. A timestamp sorts after every numbered migration and
// timestamps sort among themselves by time, and migrationid.Check holds a set
// to that rule: the daemon's numbered series closed at
// 0067_phase_assignment.up.sql (migrationid's closings), so a set holding a
// number above it is refused.
package migrations

import (
	"cmp"
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/migrationid"
)

//go:embed *.up.sql
var files embed.FS

// Migration is one forward migration, identified by the version its file name
// carries.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

// All reads every embedded migration in ascending version order.
func All() ([]Migration, error) {
	return Load(files)
}

// StepRecordsRollForward is the version of 20261117064152_step_starts_roll_forward.up.sql, the roll
// forward of a rollback of the release that records each step, whose header carries that
// release's way back (WayBack): the one spelling of it every test that runs, reads or re-arms that
// block names.
const StepRecordsRollForward = 20261117064152

// TaskCopies is the version of 20261201163533_task_copies.up.sql, which gives each task of a plan
// its branch, keeps the names a generation gave to its tasks and admits the outbox's task_branch,
// and whose header carries that release's way back (WayBack): the one spelling of it every test
// that migrates up to it, runs its way back or reads its version row names.
const TaskCopies = 20261201163533

// WayBack is the way back the header of migration version carries, as an operator runs it with
// the daemon stopped: the header's last paragraph, which is its "-- " comment lines after the last
// blank "--" line and before the first line that is no comment, the migration's first statement,
// each without its marker. So the prose paragraphs above it are none of it, and neither is a
// comment among the migration's statements. The paragraph is a block when its last line ends with
// ";"; a header whose last paragraph is prose, and a version not embedded, are errors, so no caller
// runs an empty block, or prose, against a store. That test is all this reads: what the block
// does is held by the test of the migration that runs it.
//
// The headers of these migrations carry a way back by that rule:
//
//   - 20261115194357_project_pause.up.sql
//   - 20261117023932_outbox_kinds_with_the_plan_record.up.sql
//   - 20261117034837_issue_plans.up.sql
//   - 20261117064152_step_starts_roll_forward.up.sql (StepRecordsRollForward)
//   - 20261120012547_set_back_observed_seq.up.sql
//   - 20261120042902_claim_agent_resume_generation.up.sql
//   - 20261120055717_dispatch_issue_value_sequences.up.sql
//   - 20261120144241_intake_failures.up.sql
//   - 20261121170714_dispatch_issue_applied_seq.up.sql
//   - 20261123050533_idle_release_keeps_no_workspace.up.sql
//   - 20261123224717_members_owed.up.sql
//   - 20261124033010_plan_earlier_givers.up.sql
//   - 20261125000600_production_check_failed_looks.up.sql
//   - 20261125023041_idle_release_declines_told_pod.up.sql
//   - 20261125023100_pod_replacements.up.sql
//   - 20261125163328_message_wake_pacing.up.sql
//   - 20261125171320_launch_model_totals.up.sql
//   - 20261126164240_run_retros.up.sql
//   - 20261127171352_production_check_look_id.up.sql
//   - 20261127193428_claim_left.up.sql
//   - 20261127204213_design_gate_verdict.up.sql
//   - 20261128145833_plan_step_agent.up.sql
//   - 20261128211638_step_owner_told.up.sql
//   - 20261129041016_drop_merge_holds.up.sql
//   - 20261129140936_pull_request_conflict_notice.up.sql
//   - 20261130114611_claim_start_work.up.sql
//   - 20261130141611_observed_step_role.up.sql
//   - 20261201163533_task_copies.up.sql
//   - 20261201174104_pull_requests_by_task.up.sql
//   - 20261201175018_task_held.up.sql
//   - 20261202002845_step_wait.up.sql
//   - 20261202002846_waited_starts.up.sql
//
// internal/textcheck's TestTheWayBackDocNamesEveryHeaderThatCarriesOne holds this list to the
// headers by name: it reads each migration file name in this comment as a name of the list.
func WayBack(version int) (string, error) {
	all, err := All()
	if err != nil {
		return "", err
	}
	return wayBack(all, version)
}

// wayBack is WayBack over the set all, which a test crafts.
func wayBack(all []Migration, version int) (string, error) {
	for _, migration := range all {
		if migration.Version != version {
			continue
		}
		var paragraph []string
		for _, line := range strings.Split(migration.SQL, "\n") {
			comment, isComment := strings.CutPrefix(line, "--")
			if !isComment {
				break
			}
			if strings.TrimSpace(comment) == "" {
				paragraph = paragraph[:0]
				continue
			}
			paragraph = append(paragraph, strings.TrimPrefix(comment, " "))
		}
		if len(paragraph) == 0 || !strings.HasSuffix(strings.TrimSpace(paragraph[len(paragraph)-1]), ";") {
			return "", fmt.Errorf("the last paragraph of the header of %s is no way back: its last line ends with no %q",
				migration.Name, ";")
		}
		return strings.Join(paragraph, "\n"), nil
	}
	return "", fmt.Errorf("no migration has version %d", version)
}

// Load reads every *.up.sql in fsys in ascending version order. A file whose
// name carries no version, and two files sharing one, are refused by name:
// either would otherwise apply in an order nobody chose or be skipped in
// silence. So is a set migrationid.Check refuses, which is what keeps a daemon
// carrying a version two branches could collide on from booting at all.
func Load(fsys fs.FS) ([]Migration, error) {
	return load(fsys, migrationid.Check)
}

// load is Load with the identifier check given, so a test can read a crafted set
// of its own few numbered migrations against its own closing number
// (migrationid.CheckClosedAt) rather than one shaped like the embedded set.
func load(fsys fs.FS, check func(map[int]string) error) ([]Migration, error) {
	names, err := fs.Glob(fsys, "*.up.sql")
	if err != nil {
		return nil, fmt.Errorf("list migrations: %w", err)
	}
	all := make([]Migration, 0, len(names))
	for _, name := range names {
		version, err := versionOf(name)
		if err != nil {
			return nil, err
		}
		sql, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		all = append(all, Migration{Version: version, Name: name, SQL: string(sql)})
	}
	slices.SortFunc(all, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	versions := make(map[int]string, len(all))
	for i, migration := range all {
		if i > 0 && migration.Version == all[i-1].Version {
			return nil, fmt.Errorf("migrations %s and %s share version %d", all[i-1].Name, migration.Name, migration.Version)
		}
		versions[migration.Version] = migration.Name
	}
	if err := check(versions); err != nil {
		return nil, err
	}
	return all, nil
}

func versionOf(name string) (int, error) {
	stem, ok := strings.CutSuffix(name, ".up.sql")
	if !ok {
		return 0, fmt.Errorf("migration %q does not end in .up.sql", name)
	}
	digits, _, ok := strings.Cut(stem, "_")
	if !ok {
		return 0, fmt.Errorf("migration %q is not named <version>_<slug>.up.sql", name)
	}
	version, err := strconv.Atoi(digits)
	if err != nil || version < 1 {
		return 0, fmt.Errorf("migration %q does not begin with a version number", name)
	}
	return version, nil
}
