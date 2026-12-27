package store

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

var survivalTableVersions = []int{
	20261223231252, 20261224031636, 20261224031758, 20261225235258, 20261225235259, 20261225235300, 20261225235301,
	20261225235302, 20261225235303, 20261225235304, 20261225235305, 20261225235306, 20261225235355, 20261225235356,
}

func TestBothCopiesOfTheLossyListNameTheFilesOfTheSurvivalTable(t *testing.T) {
	t.Parallel()
	if !slices.Equal(migrations.LossyVersions, survivalTableVersions) {
		t.Errorf("migrations.LossyVersions = %v, want the files of the survival table %v", migrations.LossyVersions, survivalTableVersions)
	}
	want := make([]string, 0, len(survivalTableVersions))
	for _, version := range survivalTableVersions {
		want = append(want, strconv.Itoa(version))
	}
	got := rowsAsText(t, migratedStore(t), `select key from upgrade_cutover, jsonb_object_keys(capture) key order by key`)
	if !slices.Equal(got, want) {
		t.Errorf("the repair migration's native cutover captures the versions %q, want the files of the survival table %q", got, want)
	}
}
