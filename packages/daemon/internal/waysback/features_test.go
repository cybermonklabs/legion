package waysback_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/waysback"
)

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func TestEachSQLFileOfTheStoreHasARuleOfTheRunner(t *testing.T) {
	t.Parallel()
	files := store.SQLFiles()
	if len(files) == 0 {
		t.Fatal("UNKNOWN: store.SQLFiles holds no file, so the test checked no rule")
	}
	features := map[string]string{}
	for _, feature := range waysback.Features {
		if _, twice := features[feature.File]; twice {
			t.Errorf("Features names %s twice", feature.File)
		}
		features[feature.File] = feature.Commit
		if !fullCommit.MatchString(feature.Commit) {
			t.Errorf("the feature commit of %s is %q, not a full commit", feature.File, feature.Commit)
		}
		if _, ok := files[feature.File]; !ok {
			t.Errorf("Features names %s, which packages/daemon/internal/store does not hold", feature.File)
		}
	}
	for name := range waysback.NotRollbackSQL {
		if _, ok := files[name]; !ok {
			t.Errorf("NotRollbackSQL names %s, which packages/daemon/internal/store does not hold", name)
		}
	}
	procedures := 0
	for name := range files {
		_, feature := features[name]
		_, other := waysback.NotRollbackSQL[name]
		switch {
		case strings.HasSuffix(name, "_way_back.sql") && !feature:
			t.Errorf("%s is a procedure a rollback runs, and Features names no commit for it: the runner would refuse every run", name)
		case strings.HasSuffix(name, "_way_back.sql"):
			procedures++
		case !other:
			t.Errorf("%s is neither a procedure of Features nor a file NotRollbackSQL names: the runner would refuse every run", name)
		}
	}
	if procedures == 0 {
		t.Fatal("UNKNOWN: packages/daemon/internal/store holds no *_way_back.sql, so the test checked no procedure")
	}
}
