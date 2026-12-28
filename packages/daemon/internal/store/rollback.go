package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// RollbackTarget names a release that a rollback takes a store back to.
type RollbackTarget string

// RollbackTo6ca8f1c4 is the release 6ca8f1c4, whose migrations are those of legion-v34.1.0: the one
// release for which this build proves which versions it lacks may stay recorded.
const RollbackTo6ca8f1c4 RollbackTarget = "6ca8f1c4"

// RollbackAction is what a rollback does with one recorded version its target lacks.
type RollbackAction string

// The actions of a rollback step. RollbackWayBack runs the last paragraph of the version's header.
// RollbackStanding leaves the version recorded, and the target runs with it, for the step's Reason.
// RollbackUnknown means nothing proves the target runs with the version recorded, and nothing in
// this build takes it back, for the step's Reason: the target may not start while it is recorded.
const (
	RollbackWayBack  RollbackAction = "way_back"
	RollbackStanding RollbackAction = "standing"
	RollbackUnknown  RollbackAction = "unknown"
)

// RollbackStep is one recorded version a rollback's target lacks: its migration (<version>_<name>,
// or "" where this build does not know the version), the step's action, the reason of a standing
// or unknown step, and, for RollbackWayBack, the way back as migrations.WayBack returns it.
type RollbackStep struct {
	Version   int64          `json:"version"`
	Migration string         `json:"migration"`
	Action    RollbackAction `json:"action"`
	Reason    string         `json:"reason,omitempty"`
	WayBack   string         `json:"-"`
}

const (
	rollbackNotKnown   = "this build does not embed it"
	rollbackNoWayBack  = "it carries no way back, and nothing proves that the release the rollback goes to runs with it recorded; its header says what going back past it needs"
	rollbackUnreadable = "this build cannot read the way back of its header"
)

var versions6ca8f1c4 = []int64{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20,
	21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40,
	41, 42, 43, 44, 45, 46, 47, 48, 49, 50, 51, 52, 53, 54, 55, 56, 57, 58, 59, 60,
	61, 62, 63, 64, 65, 66, 67,
	20261029120000, 20261029120100, 20261029120200, 20261029120300, 20261029120400, 20261029120600,
	20261029120700, 20261029120800, 20261029120900, 20261029121000, 20261029121100, 20261029121200,
	20261029195520, 20261101144900, 20261101163106, 20261101163107, 20261101201850, 20261101214123,
	20261101222725, 20261101222956, 20261102002500, 20261102003600, 20261102022056, 20261102095707,
	20261102120000, 20261102153000, 20261102154500, 20261102170500, 20261102174500, 20261102183000,
	20261102224250, 20261103183833, 20261103214558, 20261104004500, 20261104073148, 20261104153554,
	20261105004846, 20261105013427, 20261105022045, 20261105081500, 20261105183200, 20261105201323,
	20261105231916, 20261106041346, 20261106143638, 20261106150254, 20261107041812, 20261107052815,
	20261107095842, 20261107212756, 20261108000545, 20261108055000, 20261108152000, 20261108165219,
	20261108190000, 20261109060737, 20261109130413, 20261109191929, 20261110225246, 20261110233602,
	20261110235320, 20261111001612, 20261111010031, 20261111021610, 20261111041503, 20261111045636,
	20261111090000, 20261111091500, 20261111181500, 20261111212544, 20261111214351, 20261111225552,
	20261112012123, 20261112070503, 20261112180548, 20261112215432, 20261113082214, 20261113082415,
	20261113090512, 20261113110610, 20261113181500, 20261113182000, 20261114020537, 20261114031356,
	20261114061900, 20261114064234, 20261114232555, 20261115060739, 20261115121838, 20261115194357,
	20261116144907, 20261116165926, 20261116234034, 20261117000528, 20261117004117, 20261117023932,
	20261117034837, 20261117064152, 20261117112334, 20261117200337, 20261118073048, 20261119003157,
	20261119203047, 20261119232419, 20261120012547, 20261120042902, 20261120055717, 20261120144241,
	20261120210000, 20261121103000, 20261121170714, 20261122154643, 20261122212816, 20261123050533,
	20261123165139, 20261123212127, 20261123224717, 20261124022547, 20261124033010, 20261124060500,
	20261124073512, 20261124130001, 20261124143026, 20261124182040, 20261125000600, 20261125021636,
	20261125023041, 20261125023100, 20261125163328, 20261125171320, 20261125181828, 20261125212800,
	20261125223008, 20261126001514, 20261126110259, 20261126163320, 20261126164240, 20261127171352,
	20261127193428, 20261127204213, 20261128145833, 20261128145835, 20261128145838, 20261128211638,
	20261129041016, 20261129140936, 20261129151407, 20261130050204, 20261130100000, 20261130114611,
	20261130141605, 20261130141611, 20261201022639, 20261201022640, 20261201070351, 20261201072042,
	20261201074923, 20261201090000, 20261201135504, 20261201154351, 20261201160224, 20261201223437,
	20261201223438, 20261202072600, 20261202072700, 20261202073000, 20261202073001, 20261202073002,
	20261202073003, 20261202073004, 20261202073005, 20261202073007, 20261202160500, 20261202161332,
	20261203030000, 20261203030347, 20261203062644, 20261203085337, 20261203093000, 20261203095600,
	20261203110224, 20261203131223, 20261203182604, 20261203182606, 20261204000100, 20261204000200,
	20261204000201, 20261204000300, 20261204000400, 20261204000500, 20261204062900, 20261204085751,
	20261204093820, 20261204140411, 20261204192929, 20261204223521, 20261205105245, 20261205150814,
	20261205150818, 20261205154717, 20261205170634, 20261205174728, 20261205212853, 20261205224500,
	20261205230000, 20261206031656, 20261206053940, 20261206214137, 20261207001429, 20261207034849,
	20261207052802, 20261207052831, 20261207062440, 20261207090000, 20261207134402, 20261207134403,
	20261207224058, 20261208114023, 20261208143936, 20261208190641, 20261208231848, 20261209072212,
	20261209121943, 20261210084214, 20261210175931, 20261211045931, 20261211074433, 20261211093621,
	20261211095539, 20261211095649, 20261211130303, 20261211171401, 20261211232919, 20261212063940,
	20261212064021, 20261212082621, 20261212180706, 20261212194018, 20261212225005, 20261213032308,
	20261213051351, 20261213104702, 20261213141837, 20261213172834, 20261214012351, 20261214022900,
	20261214111712, 20261214234842, 20261215015540, 20261215102522, 20261215160039, 20261215202014,
	20261217002142, 20261217084900, 20261217084901, 20261217084902, 20261217084903, 20261217084904,
	20261217084905, 20261217084906, 20261217084907, 20261217084908, 20261217084909, 20261217084910,
	20261218072706, 20261218200127, 20261220022004, 20261220022005, 20261220044941, 20261220204641,
	20261221020000, 20261221025943, 20261221033209, 20261221033520, 20261221051920, 20261221053340,
	20261221094715, 20261221102339, 20261221115720, 20261221145941, 20261221213719, 20261221213720,
	20261221215139, 20261222013829, 20261222022812, 20261222023602, 20261222035058, 20261222050643,
	20261222161205, 20261222161319, 20261222161400, 20261222161500, 20261222162000, 20261222164726,
	20261222164727, 20261222164728, 20261222164729, 20261222212959, 20261223023410, 20261223063823,
	20261223090502, 20261223101322, 20261223101324, 20261223125516,
}

// standingFor6ca8f1c4 holds each version 6ca8f1c4 lacks that carries no way back and that 6ca8f1c4
// runs with recorded, with the reason. A reason that begins with "where" holds only on a store
// where its condition does; `legion store downgrade --to 6ca8f1c4` refuses each store where one
// does not (the condition of 20261224031757 in inverseConditions), and the plan of a refused boot
// names the condition for the operator to check.
var standingFor6ca8f1c4 = map[int64]string{
	20261224023049: "6ca8f1c4 reads and writes no messages table",
	20261224031757: "where no task workflow import left this store: nothing of it waits to be projected back, and 6ca8f1c4 names each column of pending_task_deliveries it reads and writes",
	20261224034600: "6ca8f1c4 reads and writes no worker_event_ids table",
	20261224171038: "6ca8f1c4 writes only 40-digit heads, which the widened checks admit",
	20261225032803: "where every task custody table is empty: 6ca8f1c4 reads and writes none of them",
	20261225065108: "where the task custody tables are empty: it changes only them",
	20261225111443: "where task_take_requests is empty: it adds a column only to it",
	20261225162633: "where task_agent_launches is empty and no task_launch_execution row is queued: it adds columns only to task_agent_launches",
	20261225205550: "where task_take_requests is empty: it changes only it",
	20261225210611: "where task_outside_grants is empty: 6ca8f1c4 reads and writes no such table",
}

// RollbackTargetVersions answers the migration versions target holds, ascending, and nil for a
// release this build has no list for.
func RollbackTargetVersions(target RollbackTarget) []int64 {
	if target == RollbackTo6ca8f1c4 {
		return slices.Clone(versions6ca8f1c4)
	}
	return nil
}

func rollbackTargetRetained(target RollbackTarget) []int64 {
	return nil
}

func rollbackTargetStanding(target RollbackTarget) map[int64]string {
	if target == RollbackTo6ca8f1c4 {
		return standingFor6ca8f1c4
	}
	return nil
}

// RollbackPlan reads schema_version through q and answers one step for each recorded version that
// target lacks, newest first: by applied_at descending, then by version descending, the order the
// ways back run in. It writes nothing. A release this build has no list for is an error.
func RollbackPlan(ctx context.Context, q UpgradePrecheckReader, target RollbackTarget) ([]RollbackStep, error) {
	if RollbackTargetVersions(target) == nil {
		return nil, fmt.Errorf("this build has no list of the migrations of %q", target)
	}
	recorded, err := recordedNewestFirstOf(ctx, q)
	if err != nil {
		return nil, err
	}
	return rollbackPlanOf(recorded, target)
}

func recordedNewestFirstOf(ctx context.Context, q UpgradePrecheckReader) ([]int64, error) {
	rows, err := q.Query(ctx, "select version::bigint from schema_version order by applied_at desc, version desc")
	if err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	return versions, nil
}

func rollbackPlanOf(recorded []int64, target RollbackTarget) ([]RollbackStep, error) {
	known, wayBack, err := rollbackKnown()
	if err != nil {
		return nil, err
	}
	return rollbackSteps(recorded, RollbackTargetVersions(target), rollbackTargetRetained(target),
		rollbackTargetStanding(target), known, wayBack), nil
}

func rollbackKnown() ([]migrations.Migration, func(int) (string, error), error) {
	all, err := migrations.All()
	if err != nil {
		return nil, nil, err
	}
	return all, migrations.WayBack, nil
}

func rollbackSteps(recorded, versions, retained []int64, standing map[int64]string, known []migrations.Migration,
	wayBack func(int) (string, error)) []RollbackStep {
	names := make(map[int64]string, len(known))
	for _, migration := range known {
		name, _, _ := strings.Cut(migration.Name, ".")
		names[int64(migration.Version)] = name
	}
	steps := []RollbackStep{}
	for _, version := range recorded {
		if slices.Contains(versions, version) || slices.Contains(retained, version) {
			continue
		}
		name, isKnown := names[version]
		if !isKnown {
			steps = append(steps, RollbackStep{Version: version, Action: RollbackUnknown, Reason: rollbackNotKnown})
			continue
		}
		step := RollbackStep{Version: version, Migration: name}
		block, err := wayBack(int(version))
		switch {
		case err == nil:
			step.Action, step.WayBack = RollbackWayBack, block
		case !errors.Is(err, migrations.ErrNoWayBack):
			step.Action, step.Reason = RollbackUnknown, rollbackUnreadable
		case standing[version] != "":
			step.Action, step.Reason = RollbackStanding, standing[version]
		default:
			step.Action, step.Reason = RollbackUnknown, rollbackNoWayBack
		}
		steps = append(steps, step)
	}
	return steps
}
