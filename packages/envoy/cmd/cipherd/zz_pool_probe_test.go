//go:build unix

package main

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func TestProbeOfThePoolCount(t *testing.T) {
	const opening = 2 * time.Second
	loginURL := storetest.DatabaseURL(t)
	slowToOpen, _ := storetest.Relay(t, loginURL, "disable", func(ctx context.Context, client, server net.Conn) {
		if clock.Real().Sleep(ctx, opening) == nil {
			(&databaseReads{}).pass(ctx, 0, client, server)
		}
	})
	_, holdPublic := holdKeyText(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	cutToken := writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n"))
	settings := func(loginURL string) []string {
		return []string{offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + loginURL,
			"BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic,
			"BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " session-move/-/*=" + pathMover + " connection-cut/-/*=" + cutBroker,
			"BROKER_NATS_SERVER_NAMES=example-hub-0", natscred.ServiceTokenFileEnvVar + "=" + cutToken}
	}
	s.start(t, settings(loginURL))
	s.start(t, settings(slowToOpen))
	watch := connectTo(t, loginURL)
	counts := func(state string) {
		rows, err := watch.Query(t.Context(), `select to_char(backend_start, 'MI:SS.MS') || ' ' || coalesce(state, '-') || ' ' || coalesce(client_port, 0) || ' | ' || left(regexp_replace(query, '\s+', ' ', 'g'), 120) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			t.Logf("LIST %s %s", state, line)
		}
		rows.Close()
		for name, pattern := range map[string]string{
			"main":   `nats_(ended|cuts)`,
			"20847":  `nats_(ended|cuts|cut_looks)`,
			"repair": `nats_(ended|cuts|cut_looks)|^(select generation|update|delete from).*session_list_looks`,
		} {
			var n int
			if err := watch.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and query ~ $1 and pid <> pg_backend_pid()`, pattern).Scan(&n); err != nil {
				t.Fatal(err)
			}
			t.Logf("PROBE %s %s %s %d", os.Getenv("PROBE_CODE"), state, name, n)
		}
	}
	counts("at-the-start")
	var from time.Time
	if err := watch.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&from); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "a look of this copy to be done", func() (int, bool) {
		var n int
		if err := watch.QueryRow(t.Context(), `select count(*) from nats_cut_looks where done_at > $1`, from).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	counts("after-a-look")
	holder, err := connectTo(t, loginURL).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	if _, err := holder.Exec(t.Context(), `lock table session_list_looks in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "a look to stand still in its middle", func() (int, bool) {
		var n int
		if err := watch.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and query like 'delete from%session_list_looks%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n, n > 0
	})
	counts("in-a-look")
}
