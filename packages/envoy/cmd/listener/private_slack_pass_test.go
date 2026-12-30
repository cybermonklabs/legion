package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func TestASlackChannelAddedToAPrivateProjectIsWithheldAMinuteLater(t *testing.T) {
	t.Parallel()
	const outsider, added, other = "ses_slack_channel_outsider", "C0123456789", "C9876543210"
	clk := clocktest.New(time.Now().Truncate(time.Millisecond))
	rig := newPrivateRigWith(t, privateRigOptions{now: clk.Now, noBucket: true})
	js := rig.harness.client.JS()
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision %s: %v", bus.PrivateProjectsBucket, err)
	}
	database, broker := migratedDispatchDatabase(t), events.NewBroker()
	person := model.Actor{Kind: "user", ID: rigHuman}
	change := func(write func(ctx context.Context, tx pgx.Tx) error) error {
		return pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error { return write(t.Context(), tx) })
	}
	setChannels := func(ctx context.Context, tx pgx.Tx, channels ...string) error {
		_, _, err := access.SetSlackChannels(ctx, tx, broker, "PRIV", channels, person, nil)
		return err
	}
	if err := change(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PRIV', 'Private', $1)`, rigHuman); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, broker, "PRIV", model.ProjectPrivate, person)
		return err
	}); err != nil {
		t.Fatalf("make PRIV private: %v", err)
	}

	bucket, err := envoybus.ConnectPrivateProjects("slack-channel-pass", []string{rig.url}, func(string) (string, bool) { return "", false }, natscred.Credential{})
	if err != nil {
		t.Fatalf("connect Dispatch to the bucket: %v", err)
	}
	t.Cleanup(bucket.Close)
	testwait.Eventually(t, "Dispatch's connection to the bucket", bucket.Connected)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		(&privateprojects.Writer{Bucket: bucket, DB: database.Pool, Events: broker, Clock: clk}).Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "Dispatch's pass over the bucket to stop", stopped)
	})
	settle := func() {
		t.Helper()
		clk.AwaitArmed(t, "the end of Dispatch's pass over the bucket", 1)
		rig.read(t)
	}
	minute := func() {
		t.Helper()
		for range time.Minute / privateProjectsRefresh {
			clk.Advance(privateProjectsRefresh)
			settle()
		}
	}
	stored := func() (channels []string, value string, revision uint64) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select slack_channels from projects where key = 'PRIV'`).Scan(&channels); err != nil {
			t.Fatalf("read PRIV's channels: %v", err)
		}
		kv, err := js.KeyValue(bus.PrivateProjectsBucket)
		if err != nil {
			t.Fatalf("open %s: %v", bus.PrivateProjectsBucket, err)
		}
		entry, err := kv.Get("PRIV")
		if err != nil {
			t.Fatalf("read PRIV's entry: %v", err)
		}
		return channels, string(entry.Value()), entry.Revision()
	}

	settle()
	standIn := startSessionStandIn(t, rig.url, outsider, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(outsider, "OPEN"), outsider, "notifications.slack.>"), http.StatusOK, "the outsider's follow of the workspace")
	const addedTopic, otherTopic = "notifications.slack.T123." + added + ".message", "notifications.slack.T123." + other + ".message"
	early, _ := rig.storeEvent(t, addedTopic)
	control, _ := rig.storeEvent(t, otherTopic)
	requireFrames(t, standIn.receive(t, 2), early, control)

	if err := change(func(ctx context.Context, tx pgx.Tx) error { return setChannels(ctx, tx, added) }); err != nil {
		t.Fatalf("add %s to PRIV: %v", added, err)
	}
	minute()
	rig.storeEvent(t, addedTopic)
	marker, _ := rig.storeEvent(t, otherTopic)
	requireMarkerFirst(t, outsider+", a minute after the channel was added,", standIn, marker)

	channels, value, revision := stored()
	failed := errors.New("a later part of the change failed")
	if err := change(func(ctx context.Context, tx pgx.Tx) error {
		if err := setChannels(ctx, tx, other); err != nil {
			return err
		}
		return failed
	}); !errors.Is(err, failed) {
		t.Fatalf("the change that fails after its write answers %v, want %v", err, failed)
	}
	minute()
	if after, entry, at := stored(); !slices.Equal(after, channels) || entry != value || at != revision {
		t.Errorf("after a failed change PRIV has channels %v and entry %q at %d, want %v and %q at %d", after, entry, at, channels, value, revision)
	}
	rig.storeEvent(t, addedTopic)
	marker, _ = rig.storeEvent(t, otherTopic)
	requireMarkerFirst(t, outsider+", a minute after the failed change,", standIn, marker)
}
