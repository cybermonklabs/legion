package store

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func precheckErrorOf(precheck UpgradePrecheck) string {
	if precheck.Error == nil {
		return ""
	}
	return *precheck.Error
}

// The precheck answers as the boot does over a store this build would convert but for a version it
// records that this build does not embed. The boot refuses that store before any schema change:
// unknown with the schema code where nothing else refuses, and refused where a class refuses. The
// precheck gives the same status, the same code and the same findings, one for each such version,
// and the boot's refusal names each such version in one finding line. Its control is the same
// store with every version embedded, which the precheck reads clean and the boot converts.
func TestThePrecheckAnswersAsTheBootOverAVersionThisBuildDoesNotEmbed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unembedded []int64
		stopped    bool
		status     string
		code       string
	}{
		{name: "every version embedded", status: "clean"},
		{name: "one version this build does not embed", unembedded: []int64{29990101000000}, status: "unknown", code: "schema"},
		{name: "two versions this build does not embed", unembedded: []int64{29990101000000, 29990101000001},
			status: "unknown", code: "schema"},
		{name: "a version this build does not embed and a claim an operator stopped", unembedded: []int64{29990101000000},
			stopped: true, status: "refused"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := sOldStore(t)
			if row.stopped {
				seedTheLiftClass(t, st)
			} else {
				recordBoot(t, st, precheckProject)
			}
			for _, version := range row.unembedded {
				execAll(t, st, "insert into schema_version (version) values ("+strconv.FormatInt(version, 10)+")")
			}

			precheck := precheckRead(t, st, precheckProject)
			applied, err := bootingStore(t, dsn, precheckProject).MigrateForBoot(testwait.Context(t), precheckProject)

			if precheck.Status != row.status || precheckErrorOf(precheck) != row.code {
				t.Errorf("the precheck is %q with the error %q and the findings %+v; want %q with the error %q",
					precheck.Status, precheckErrorOf(precheck), precheck.Findings, row.status, row.code)
			}
			if row.stopped && len(findingsOfClass(precheck, liftCase(t).version, liftClass)) != 1 {
				t.Errorf("the precheck names the findings %+v; want one of %s beside the versions", precheck.Findings, liftClass)
			}
			for _, version := range row.unembedded {
				named := slices.DeleteFunc(slices.Clone(precheck.Findings), func(finding UpgradeFinding) bool { return finding.Migration != version })
				if len(named) != 1 || named[0].Rows != 1 || len(named[0].Issues) != 0 || named[0].Condition == "" {
					t.Errorf("the precheck names the version %d in the findings %+v; want one finding of one row and no issue", version, named)
				}
			}
			if len(row.unembedded) == 0 {
				if err != nil || applied == 0 {
					t.Fatalf("the boot of a store whose versions this build all embeds applied %d, %v; want the conversion", applied, err)
				}
				if precheck.Findings == nil || len(precheck.Findings) != 0 {
					t.Errorf("the precheck of a store the boot converts names the findings %+v; want []", precheck.Findings)
				}
				return
			}
			var refused *UpgradeRefusedError
			if !errors.As(err, &refused) || applied != 0 {
				t.Fatalf("the boot applied %d, %v; want an *UpgradeRefusedError before any migration", applied, err)
			}
			if refused.Result.Status != precheck.Status || precheckErrorOf(refused.Result) != precheckErrorOf(precheck) ||
				!reflect.DeepEqual(refused.Result.Findings, precheck.Findings) {
				t.Errorf("the boot refused with %q, the error %q and the findings %+v; the precheck answered %q, %q and %+v",
					refused.Result.Status, precheckErrorOf(refused.Result), refused.Result.Findings,
					precheck.Status, precheckErrorOf(precheck), precheck.Findings)
			}
			for _, version := range row.unembedded {
				lines := slices.DeleteFunc(refused.FindingLines(), func(line string) bool {
					return !slices.Contains(strings.Fields(line), strconv.FormatInt(version, 10))
				})
				if len(lines) != 1 {
					t.Errorf("the boot's refusal names the version %d in the finding lines %q; want it named once", version, lines)
				}
			}
		})
	}
}
