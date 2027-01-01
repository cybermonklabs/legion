package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	dispatchStateReadOriginVariable = "LEGION_DISPATCH_STATE_READ_ORIGIN"
	dispatchCheckInInterval         = 30 * time.Second
	dispatchCheckInTimeout          = 15 * time.Second
)

func dispatchStateReadOrigin(environ []string) (string, error) {
	raw, _ := envValue(environ, dispatchStateReadOriginVariable)
	if raw == "" {
		return "", nil
	}
	origin, err := url.Parse(raw)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		strings.ContainsAny(raw, "?#") || (origin.EscapedPath() != "" && origin.EscapedPath() != "/") {
		return "", fmt.Errorf("%s must be an HTTPS origin with a host and without credentials, a query, a fragment or a path other than /", dispatchStateReadOriginVariable)
	}
	return origin.Scheme + "://" + origin.Host, nil
}

func dispatchCheckInPodUID(ctx context.Context, environ []string) string {
	getenv := func(name string) string {
		value, _ := envValue(environ, name)
		return strings.TrimSpace(value)
	}
	if uid := getenv("POD_UID"); uid != "" {
		return uid
	}
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return ""
	}
	projected, ok := identity.(*cipherclient.ProjectedToken)
	if !ok {
		return ""
	}
	_, uid, _ := projected.ReadPodIdentity(ctx)
	return uid
}

type dispatchCheckInConfig struct {
	origin, build, podUID string
	epoch                 int64
}

type dispatchCheckIn struct {
	client   *dispatch.HTTPClient
	project  string
	epoch    int64
	log      *slog.Logger
	metadata func(context.Context) (legion.CheckIn, error)
	capture  func(context.Context) (api.State, error)
}

func (w *workflowRuntime) runDispatchCheckIn(ctx context.Context, stopping context.Context, state *source) {
	client, ok := w.dispatch.(*dispatch.HTTPClient)
	if !ok {
		return
	}
	cfg := w.dispatchCheckIn
	client = client.ForStateReads(cfg.origin)
	if !client.StateReadsUseHTTPS() {
		return
	}
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(stopping, cancel)
	defer stop()
	reporter := dispatchCheckIn{
		client: client, project: w.dispatchProject, epoch: cfg.epoch, log: w.log,
		metadata: func(ctx context.Context) (legion.CheckIn, error) {
			return state.dispatchCheckInMetadata(ctx, cfg)
		},
		capture: state.snapshotForDispatch,
	}
	reporter.run(active, dispatchCheckInInterval)
}

func (s *source) dispatchCheckInMetadata(ctx context.Context, cfg dispatchCheckInConfig) (legion.CheckIn, error) {
	if s == nil || s.store == nil || s.store.Pool() == nil || s.records == nil || s.stateRun == "" {
		return legion.CheckIn{}, errors.New("the daemon's state publisher is unavailable")
	}
	ticks := time.NewTicker(dispatchSnapshotPollInterval)
	defer ticks.Stop()
	for {
		position, err := store.ReadOnly(ctx, s.store.Pool(), "read the committed Dispatch check-in position", func(ctx context.Context, tx pgx.Tx) (record.StatePublication, error) {
			return s.records.StatePublication(ctx, tx, s.project)
		})
		if err != nil {
			return legion.CheckIn{}, err
		}
		if position.StateID != "" && position.Seq > 0 {
			return legion.CheckIn{
				Build: cfg.build, PodUID: cfg.podUID, StateContract: api.DaemonAPIVersion(),
				StateID: position.StateID, StateRun: s.stateRun, StateSeq: position.Seq,
			}, nil
		}
		select {
		case <-ctx.Done():
			return legion.CheckIn{}, ctx.Err()
		case <-ticks.C:
		}
	}
}

type dispatchStateReadUpload struct {
	requestID string
	epoch     int64
	uploadBy  time.Time
}

func (r dispatchCheckIn) run(ctx context.Context, every time.Duration) {
	ticks := time.NewTicker(every)
	defer ticks.Stop()
	var pending *dispatchStateReadUpload
	var activeID, latestID string
	var cancelUpload context.CancelFunc
	var uploadDone <-chan struct{}
	recent := make(map[string]time.Time)
	defer func() {
		if uploadDone != nil {
			<-uploadDone
		}
	}()
	checkIn := func() {
		grant, epoch, err := r.checkIn(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.log.Warn("Dispatch daemon check-in failed", "project", r.project, "error", err)
			return
		}
		if grant == nil || grant.RequestID == activeID || grant.RequestID == latestID {
			return
		}
		if _, duplicate := recent[grant.RequestID]; duplicate {
			return
		}
		now := time.Now()
		if !now.Before(grant.UploadBy) {
			r.log.Warn("Dispatch granted an expired state read", "project", r.project, "request", grant.RequestID)
			return
		}
		uploadBy := grant.UploadBy
		if localLimit := now.Add(legion.StateReadTransferWindow); localLimit.Before(uploadBy) {
			uploadBy = localLimit
		}
		for id, deadline := range recent {
			if !deadline.After(now) {
				delete(recent, id)
			}
		}
		recent[grant.RequestID] = uploadBy
		latestID = grant.RequestID
		pending = &dispatchStateReadUpload{requestID: grant.RequestID, epoch: epoch, uploadBy: uploadBy}
		if cancelUpload != nil {
			cancelUpload()
		}
	}
	if ctx.Err() == nil {
		checkIn()
	}
	for ctx.Err() == nil {
		if uploadDone == nil && pending != nil {
			next := *pending
			pending = nil
			uploading, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			activeID, cancelUpload, uploadDone = next.requestID, cancel, done
			go func() {
				defer close(done)
				defer cancel()
				if err := r.upload(uploading, next); err != nil && uploading.Err() == nil {
					r.log.Warn("Dispatch state read upload failed", "project", r.project, "request", next.requestID, "error", err)
				}
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
			checkIn()
		case <-uploadDone:
			activeID, cancelUpload, uploadDone = "", nil, nil
		}
	}
}

func (r dispatchCheckIn) checkIn(ctx context.Context) (*legion.StateReadGrant, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchCheckInTimeout)
	defer cancel()
	info, err := r.metadata(ctx)
	if err != nil {
		return nil, 0, err
	}
	epoch := r.epoch
	if epoch > 0 {
		raised, err := r.client.StateReadFenceRaised(ctx, r.project)
		if err != nil {
			return nil, 0, fmt.Errorf("read Dispatch fence before check-in: %w", err)
		}
		if !raised {
			epoch = 0
		}
	}
	grant, err := r.client.CheckIn(ctx, r.project, epoch, info)
	return grant, epoch, err
}

func (r dispatchCheckIn) upload(ctx context.Context, read dispatchStateReadUpload) error {
	transferring, cancel := context.WithDeadline(ctx, read.uploadBy)
	defer cancel()
	if err := transferring.Err(); err != nil {
		return err
	}
	state, err := r.capture(transferring)
	if err != nil {
		return fmt.Errorf("capture state read: %w", err)
	}
	if err := transferring.Err(); err != nil {
		return err
	}
	body, err := json.Marshal(api.CurrentObservedState(state))
	if err != nil {
		return fmt.Errorf("encode state read: %w", err)
	}
	if err := r.client.UploadStateRead(transferring, r.project, read.requestID, read.epoch, body); err != nil {
		return fmt.Errorf("upload state read: %w", err)
	}
	r.log.Info("Dispatch state read uploaded", "project", r.project, "request", read.requestID,
		"stateId", state.Daemon.StateID, "stateRun", state.Daemon.StateRun, "stateSeq", state.Daemon.StateSeq)
	return nil
}
