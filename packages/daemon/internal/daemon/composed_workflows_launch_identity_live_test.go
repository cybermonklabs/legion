//go:build e2e

package daemon

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (f *composedOutside) waitForPullOfIssue(pull composedPull, issue string) {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	testwait.WithinPolling(f.t, time.Minute, testwait.Poll, "Dispatch to store the opened pull for its issue", func() bool {
		var stored bool
		if err := conn.QueryRow(f.t.Context(), `select exists (
			select 1 from pull_request_heads where lower(repo) = $1 and number = $2 and head_sha = $3 and issue_key = $4 and attribution_complete
		)`, composedSourceRepo, pull.number, pull.head, issue).Scan(&stored); err != nil {
			f.t.Fatal(err)
		}
		return stored
	})
}

func (f *composedOutside) launchConfirmations(mark int, issue string) []proxyRecord {
	return slices.DeleteFunc(f.proxy.landedSince(mark), func(sent proxyRecord) bool {
		route, _, _ := strings.Cut(sent.Route, "?")
		_, number, confirmation := strings.Cut(route, "/launches/")
		return sent.Method != http.MethodPut || !strings.HasPrefix(route, "/api/v2/issues/"+issue+"/runs/") ||
			!confirmation || number == "" || strings.Contains(number, "/")
	})
}

func (f *composedOutside) implementerLaunches(issue string) []composedLaunch {
	return slices.DeleteFunc(f.workerRuntimes[f.home].launchesFor(issue), func(launch composedLaunch) bool {
		return launch.spec.Role != claim.RoleImplementer
	})
}
