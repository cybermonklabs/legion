package store

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const coldPathClasses = `
  (1, 'version.upgrade_recorded', 'all 26', 'store already holds an upgrade version; these checks read a 6ca8f1c4 store only', true),
  (2, 'version.old_missing', 'schema_version', 'store lacks 20261223125516 or 20261218200127', true),
  (3, 'wait.legacy_agent', '20261218200127:129-132', 'agent wait no release ever ends', true),
  (10, 'claim.suspended.operator', '259:33 301:52', 'deliberate stop lost: queued, restarts at its step', true),
  (11, 'claim.suspended.controller', '259:33 301:52', 'deliberate stop lost: queued, restarts at its step', true),
  (12, 'claim.suspended.released_idle', '258:178 301:52', 'idle release: queued, session kept, restarts when its step starts', false),
  (13, 'claim.suspended.released_by_open_pause', '258:178 301:52', 'pause stop: queued, open pause holds it until resume', false),
  (14, 'claim.suspended.project_release', '301:49-52 306:31-36', 'kept: marked release_stopped, boot restarts it', false),
  (15, 'claim.suspended.daemon', '301:52', 'automatic: queued, restarts by rule as on 6ca8f1c4', false),
  (16, 'claim.suspended.exit', '301:52,54', 'automatic: queued, its exitWake start kept', false),
  (17, 'claim.suspended.no_source', '301:52', 'no stop authority: queued', false),
  (18, 'claim.suspended.kept_phase_task', '258:178 259:33 301:52 305:31-33', 'phase task kept on 6ca8f1c4, retired by v36', true),
  (19, 'claim.suspended.locator', '301:52', 'locator cleared', false),
  (20, 'claim.suspended.step_suspended', '301:56', 'column dropped', false),
  (21, 'claim.retired.stop_marked', '303:23 304:93', 'deliberate stop lost: queued, restarts at its step', true),
  (22, 'claim.retired.start_outlived', '303:24', 'start the stop refused becomes runnable', true),
  (23, 'claim.retired.unmarked', '304:92-93 305:31-33', 'ended session: queued, task kept', false),
  (24, 'claim.launch_uncertain', '304:94', 'launching: boot ends the unfinished launch', false),
  (30, 'pause.open', '302:21-23', 'kept; an operator pause also stops the controller on v36', false),
  (31, 'pause.owed_stop', '302:21-23', 'kept', false),
  (32, 'pause.held_wake', '258:192', 'held wake dropped; queued start rows stay', false),
  (33, 'pause.pod_hold', '258:197', 'pause pod hold dropped; v36 pause keeps pods', false),
  (34, 'pause.replacement_hold', '258:190', 'column dropped', false),
  (40, 'release.idle.uncommitted', '258:155-159,186-187', 'mark and its rows deleted; no teardown ran; pod kept', false),
  (41, 'release.idle.uncommitted.start_added', '258:161-177', 'start queued: restarts at boot in its pod', false),
  (42, 'release.idle.uncommitted.rows_deleted', '258:155-159', 'check, role stops, teardown deleted', false),
  (43, 'release.idle.committed', '258:186 356:89,96', 'teardown row deleted; may be in flight; workspace was clean', false),
  (44, 'release.idle.recorded', '356:95-96', 'teardown done; record dropped', false),
  (45, 'release.unowned', '356:89-96', 'mark and teardown deleted; no claim stopped', false),
  (46, 'release.queued.teardown', '258:155-159 356:89', 'deleted', false),
  (47, 'release.queued.role_stop', '258:155-159,183', 'deleted', false),
  (48, 'release.queued.workspace_check', '258:155-159 356:90-92', 'deleted; close checks kept', false),
  (49, 'release.resume_mark', '258:160', 'start kept, mark dropped', false),
  (50, 'release.history', '356:95', 'history dropped', false),
  (51, 'release.session_snapshot', '356:94', 'unsent release events dropped', false),
  (52, 'release.give_up', '258:196', 'history dropped', false),
  (53, 'release.unowned_operator_hold', '259:38', 'hold record deleted', false),
  (60, 'wake.open', '258:192', 'wake record dropped; queued start rows stay', false),
  (61, 'wake.backstop_armed', '258:194', 'timed wake dropped', false),
  (62, 'wake.backstop_start', '300:18', 'queued start deleted', false),
  (63, 'wake.exit_start', '301:54', 'start kept, mark dropped', false),
  (64, 'stop.queued_suspend', '301:53', 'renamed end_session: ends the session', false),
  (65, 'wake.listener_report', '258:195', 'table dropped', false),
  (70, 'hold.person', '231252:62-70,543-585', 'held or escalated hold ends; step starts again', true),
  (71, 'hold.daemon', '231252:62-70,543-585', 'children or plan-sinks hold converted by design', false),
  (72, 'notice.hold_notices', '231252:591', 'queued notice deleted', false),
  (80, 'task.branch_prep', '031636:88-92 031758:44-45', 'deleted, kept whole in a side table', false),
  (81, 'task.git_writes', '031636:79-95', 'deleted, kept whole in a side table', false),
  (82, 'task.join_wait', '031636', 'kept; boot settles it', false),
  (90, 'notice.controller_provider_errors', '355:19', 'queued notice deleted', false)`

const coldPathNewVersions = `
  (20261223231252), (20261224023049), (20261224031636), (20261224031758), (20261224034600),
  (20261224053600), (20261224055525), (20261224064840), (20261224080503), (20261224110445),
  (20261224115612), (20261224115613), (20261224115614), (20261224171038), (20261225235258),
  (20261225235259), (20261225235300), (20261225235301), (20261225235302), (20261225235303),
  (20261225235304), (20261225235305), (20261225235306), (20261225235355), (20261225235356),
  (20261226063429)`

const coldPathFirstSuspensionClass = 10

type coldPathClass struct {
	order int
	name  string
	stops bool
	named []int64
}

var coldPathRow = regexp.MustCompile(`\((\d+), '([^']+)', '([^']+)', '[^']*', (true|false)\)`)

func coldPathUpgrade(t *testing.T) []int64 {
	t.Helper()
	var upgrade []int64
	for _, field := range regexp.MustCompile(`\d+`).FindAllString(coldPathNewVersions, -1) {
		version, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			t.Fatalf("read the cold path's version %q: %v", field, err)
		}
		upgrade = append(upgrade, version)
	}
	return upgrade
}

func coldPathSuspensionClasses(t *testing.T) []coldPathClass {
	t.Helper()
	upgrade := coldPathUpgrade(t)
	rows := coldPathRow.FindAllStringSubmatch(coldPathClasses, -1)
	if len(rows) != strings.Count(coldPathClasses, "\n") {
		t.Fatalf("read %d rows of the cold path's class table, which holds %d lines", len(rows), strings.Count(coldPathClasses, "\n"))
	}
	var classes []coldPathClass
	for _, row := range rows {
		order, err := strconv.Atoi(row[1])
		if err != nil {
			t.Fatalf("read the order of %s: %v", row[2], err)
		}
		if order < coldPathFirstSuspensionClass {
			continue
		}
		class := coldPathClass{order: order, name: row[2], stops: row[4] == "true"}
		for _, place := range strings.Fields(row[3]) {
			digits, _, _ := strings.Cut(place, ":")
			at := slices.IndexFunc(upgrade, func(version int64) bool { return strings.HasSuffix(strconv.FormatInt(version, 10), digits) })
			if at < 0 || slices.ContainsFunc(upgrade[at+1:], func(version int64) bool {
				return strings.HasSuffix(strconv.FormatInt(version, 10), digits)
			}) {
				t.Fatalf("the cold path names migration %q for %s, which is not one version of the upgrade", digits, class.name)
			}
			class.named = append(class.named, upgrade[at])
		}
		classes = append(classes, class)
	}
	return classes
}

func coldPathStops(t *testing.T) map[string]bool {
	t.Helper()
	stops := map[string]bool{}
	for _, class := range coldPathSuspensionClasses(t) {
		stops[class.name] = class.stops
	}
	return stops
}

var coldPathCitation = regexp.MustCompile(`^(\d+):(\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)$`)

func TestEachLineTheColdPathCitesIsAStatementOfItsMigration(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	upgrade := coldPathUpgrade(t)
	cited := 0
	for _, row := range coldPathRow.FindAllStringSubmatch(coldPathClasses, -1) {
		for _, place := range strings.Fields(row[3]) {
			if !strings.Contains(place, ":") {
				continue
			}
			match := coldPathCitation.FindStringSubmatch(place)
			if match == nil {
				t.Errorf("%s cites %q, which is no migration followed by its lines", row[2], place)
				continue
			}
			at := slices.IndexFunc(all, func(migration migrations.Migration) bool {
				version := int64(migration.Version)
				if len(match[1]) == 14 {
					return strconv.FormatInt(version, 10) == match[1]
				}
				return slices.Contains(upgrade, version) && strings.HasSuffix(strconv.FormatInt(version, 10), match[1])
			})
			if at < 0 {
				t.Errorf("%s cites %q, and no embedded migration of the upgrade ends in %s", row[2], place, match[1])
				continue
			}
			lines := strings.Split(all[at].SQL, "\n")
			for _, span := range strings.Split(match[2], ",") {
				from, to, ranged := strings.Cut(span, "-")
				first, _ := strconv.Atoi(from)
				last := first
				if ranged {
					last, _ = strconv.Atoi(to)
				}
				if last < first {
					t.Errorf("%s cites lines %s of %s, which run backwards", row[2], span, all[at].Name)
					continue
				}
				for _, line := range slices.Compact([]int{first, last}) {
					if line < 1 || line > len(lines) {
						t.Errorf("%s cites line %d of %s, which has %d lines", row[2], line, all[at].Name, len(lines))
						continue
					}
					if text := strings.TrimSpace(lines[line-1]); text == "" || strings.HasPrefix(text, "--") {
						t.Errorf("%s cites line %d of %s, %q, which is no statement", row[2], line, all[at].Name, text)
					}
				}
				cited++
			}
		}
	}
	if cited == 0 {
		t.Fatal("the cold path's class table cites no line of a migration")
	}
}
