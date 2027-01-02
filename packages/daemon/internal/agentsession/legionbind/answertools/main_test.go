package answertools

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const sessionDBPrefix = "legion_answertools"

// sessionDB is the migrated session log each driver test clones.
var sessionDB testdb.Template

func TestMain(m *testing.M) {
	os.Exit(sessionDB.Main(sessionDBPrefix, func(ctx context.Context, dsn string) error {
		l, err := sessionlog.Open(ctx, dsn, sessionlog.Config{})
		if err != nil {
			return err
		}
		defer l.Close()
		_, err = l.Migrate(ctx)
		return err
	}, func() int { return testwait.Run(m) }))
}
