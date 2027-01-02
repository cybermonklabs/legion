package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stampOfTheHead = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"

// TestTheStampedHeadAnnouncesItReadsNoMessageTable: this tree's stamped server reaches its fleet's
// agreement on its build, and its row of server_build_announcements records that it reads no
// message table.
func TestTheStampedHeadAnnouncesItReadsNoMessageTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, nats := multiprocessNATS(t)
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-c1", stampOfTheHead, serverTag)
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: binary,
	})
	process.waitHealthy(t)
	readsNone := testwait.Until(t, "the stamped head to announce its build", func() (withOutput[string], bool) {
		var reads *bool
		err := database.Pool.QueryRow(context.Background(),
			`select reads_no_message_table from server_build_announcements where commit = $1 order by seq desc limit 1`, stampOfTheHead).Scan(&reads)
		if errors.Is(err, pgx.ErrNoRows) {
			return readWith("no announcement yet", process.Output), false
		}
		if err != nil {
			t.Fatalf("read the announcement: %v", err)
		}
		if reads == nil {
			return readWith("reads_no_message_table=null", process.Output), true
		}
		return readWith(fmt.Sprintf("reads_no_message_table=%t", *reads), process.Output), true
	})
	if readsNone.read != "reads_no_message_table=true" {
		t.Errorf("the stamped head's announcement records %s, want that it reads no message table", readsNone.read)
	}
}
