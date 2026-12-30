package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenfd"
)

const historicalMailInventoryCommand = "inventory-historical-controller-mail"
const historicalMailPositionCommand = "serve-historical-mail-position"
const historicalMailInventoryScope = "controller-mailboxes"

type historicalMailInventory struct {
	Status           string                      `json:"status"`
	Scope            string                      `json:"scope"`
	Reason           string                      `json:"reason,omitempty"`
	StreamID         string                      `json:"stream_id,omitempty"`
	Before           *bus.HistoricalMailBoundary `json:"stream_before,omitempty"`
	After            *bus.HistoricalMailBoundary `json:"stream_after,omitempty"`
	Registered       int                         `json:"registered_sessions,omitempty"`
	Roles            []historicalMailRole        `json:"controller_roles,omitempty"`
	Takeovers        []historicalMailTakeover    `json:"takeovers,omitempty"`
	Mailboxes        []historicalMailMailbox     `json:"mailboxes,omitempty"`
	KeptLanes        []historicalMailKeptLane    `json:"kept_role_lanes,omitempty"`
	MessagesExamined uint64                      `json:"messages_examined,omitempty"`
	Ambiguous        *uint64                     `json:"ambiguous_copies,omitempty"`
	ProvenDeliberate uint64                      `json:"proven_deliberate_copies,omitempty"`
	CanonicalFeeds   uint64                      `json:"canonical_feed_copies,omitempty"`
	Resolved         uint64                      `json:"resolved_custody_copies,omitempty"`
	CustodyRows      *uint64                     `json:"custody_rows_examined,omitempty"`
}

type historicalMailRole struct {
	Role     string `json:"role"`
	Holder   string `json:"holder_session_id"`
	Previous string `json:"previous_session_id,omitempty"`
	Revision uint64 `json:"revision"`
}

type historicalMailTakeover struct {
	Subject   string             `json:"subject"`
	Sequence  uint64             `json:"sequence"`
	Successor string             `json:"successor_session_id,omitempty"`
	Record    bus.TakeoverRecord `json:"record"`
}

type historicalMailMailbox struct {
	Session    string                      `json:"session_id"`
	Registered bool                        `json:"registered"`
	Before     *bus.HistoricalMailboxFloor `json:"floor_before,omitempty"`
	After      *bus.HistoricalMailboxFloor `json:"floor_after,omitempty"`
	Subjects   []historicalMailSubject     `json:"subjects"`
}

type historicalMailSubject struct {
	Subject    string   `json:"subject"`
	First      uint64   `json:"first_sequence"`
	Last       uint64   `json:"last_sequence"`
	Examined   uint64   `json:"messages_examined"`
	Deliberate []uint64 `json:"proven_deliberate_sequences,omitempty"`
	Feeds      []uint64 `json:"canonical_feed_sequences,omitempty"`
	historicalMailDebt
}

type historicalMailDebt struct {
	Ambiguous []uint64                   `json:"ambiguous_sequences,omitempty"`
	Settled   []uint64                   `json:"settled_historical_sequences,omitempty"`
	Resolved  []historicalMailResolution `json:"resolved_custody,omitempty"`
}

type historicalMailCoordinates struct {
	subject  string
	storedAt time.Time
}

type historicalMailResolution struct {
	Original    uint64 `json:"original_sequence"`
	Replacement uint64 `json:"replacement_sequence"`
}

type historicalMailKeptLane struct {
	Role          string `json:"role"`
	Subject       string `json:"subject"`
	CursorSubject string `json:"cursor_subject"`
	Cursor        uint64 `json:"cursor_sequence"`
	Finished      uint64 `json:"finished_through"`
	Examined      uint64 `json:"messages_examined"`
	historicalMailDebt
}

func isHistoricalMailPositionRequest(r *http.Request) bool {
	sessionPath, prefix := strings.CutPrefix(r.URL.Path, "/v1/sessions/")
	session, suffix := strings.CutSuffix(sessionPath, "/historical-mail-position")
	return r.Method == http.MethodPost && prefix && suffix && session != "" && !strings.Contains(session, "/")
}

func historicalMailPositionHandler(d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.dispatchPrincipal == "" || verifiedPrincipal(r) != d.dispatchPrincipal {
			writeJSONError(w, http.StatusForbidden, "only Dispatch can read a historical mailbox position")
			return
		}
		if !d.historicalMailPosition {
			writeJSONError(w, http.StatusServiceUnavailable, "UNKNOWN: this listener does not serve historical mailbox positions")
			return
		}
		var request listenerwire.HistoricalMailPositionRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid historical mailbox position request")
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
			writeJSONError(w, http.StatusBadRequest, "invalid historical mailbox position request")
			return
		}
		session, direct := bus.HistoricalDirectMailboxSession(request.Subject)
		if !direct || session != r.PathValue("session") || len(request.Nonce) != 26 ||
			request.StreamID == "" || request.StreamEpoch <= 0 || request.Sequence == 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid historical mailbox position coordinates")
			return
		}
		ctx, cancel := d.clk().WithTimeout(r.Context(), bus.PublishBound/2)
		defer cancel()
		answer, err := d.client.ConfirmHistoricalMailPosition(ctx, session, request)
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "UNKNOWN: historical mailbox position could not be verified")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, answer)
	}
}

func runHistoricalMailPosition(args []string, stdout, stderr io.Writer) int {
	const usage = "usage: envoy-listener serve-historical-mail-position\nServe Dispatch's read-only position proof while mailbox admission is held.\n"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serveHistoricalMailPosition(ctx); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func serveHistoricalMailPosition(ctx context.Context) error {
	cfg, err := config.Load(9020)
	if err != nil {
		return err
	}
	if cfg.NoSessionConsumerGrant || cfg.HostListener || len(cfg.EdgeProjects) != 0 {
		return errors.New("historical mailbox position needs a full listener's broker grant")
	}
	issuer, audience, err := resolveListenerOIDCConfig(os.Getenv)
	if err != nil {
		return err
	}
	accounts, err := resolveListenerOIDCAccounts(os.Getenv, issuer)
	if err != nil {
		return err
	}
	principal, err := resolveListenerDispatchPrincipal(os.Getenv, issuer, accounts, nil)
	if err != nil {
		return err
	}
	if principal == "" || !slices.Equal(accounts, []string{principal}) {
		return errors.New("historical mailbox position needs one Dispatch issuer, audience and principal")
	}
	client, err := bus.Connect(cfg.NATSURLs, bus.WithName("envoy-"+historicalMailPositionCommand),
		bus.WithConsumerNames(cfg.ConsumerNames), bus.WithStreamMessageReads())
	if err != nil {
		return errors.New("connect to the listener's notification broker")
	}
	defer client.Close()
	verifier := oidc.NewLazyVerifier(issuer, audience, listenerDiscoveryOptions...)
	go verifier.Run(ctx)
	logger := logging.New(cfg.MachineID)
	deps := &listenerDeps{client: client, dispatchPrincipal: principal, historicalMailPosition: true}
	mux := http.NewServeMux()
	mux.Handle("POST "+listenerwire.HistoricalMailPositionRoute,
		apiAuth(listenerAPIAuth{verifier: verifier, logger: logger}, historicalMailPositionHandler(deps)))
	health := func(w http.ResponseWriter, _ *http.Request) {
		if !client.Connected() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /livez", health)
	mux.HandleFunc("GET /readyz", health)
	var bound net.Listener
	if cfg.ListenSocket != nil {
		bound, err = listenfd.Adopt(*cfg.ListenSocket)
	} else {
		bound, err = net.Listen("tcp", cfg.ListenAddress())
	}
	if err != nil {
		return err
	}
	defer bound.Close()
	server := newHTTPServer(mux, bus.PublishBound)
	done := make(chan error, 1)
	go func() { done <- server.Serve(bound) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), bus.PublishBound)
		defer cancel()
		defer server.Close()
		return server.Shutdown(shutdown)
	}
}

func runHistoricalMailInventory(args []string, stdout, stderr io.Writer) int {
	const usage = "usage: envoy-listener inventory-historical-controller-mail\nRun with the full session-serving NATS listener grant after fencing old writers and holding admission.\n"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	report, err := readHistoricalMailInventory(ctx)
	status := 0
	if err != nil {
		report = historicalMailInventory{Status: "UNKNOWN", Scope: historicalMailInventoryScope, Reason: err.Error()}
		status = 1
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "cannot write the mailbox inventory receipt")
		return 1
	}
	return status
}

func readHistoricalMailInventory(ctx context.Context) (historicalMailInventory, error) {
	var report historicalMailInventory
	cfg, err := config.Load(9020)
	if err != nil {
		return report, fmt.Errorf("load listener settings: %w", err)
	}
	client, err := bus.Connect(cfg.NATSURLs, bus.WithName("envoy-"+historicalMailInventoryCommand),
		bus.WithConsumerNames(cfg.ConsumerNames), bus.WithStreamMessageReads())
	if err != nil {
		return report, errors.New("connect to the listener's notification broker")
	}
	defer client.Close()
	return inventoryHistoricalMail(ctx, client)
}

func inventoryHistoricalMail(ctx context.Context, client *bus.Client) (historicalMailInventory, error) {
	var report historicalMailInventory
	if err := client.ProbeConsumerCalls(ctx); err != nil {
		return report, fmt.Errorf("the session consumer list is unreadable: %w", err)
	}
	before, err := client.HistoricalMailInventoryBoundary(ctx)
	if err != nil {
		return report, err
	}
	ctx = bus.WithStreamReach(ctx, before.LastSequence)
	selection, err := client.HistoricalMailSelection(ctx, before.StreamID)
	if err != nil {
		return report, err
	}
	registered := make(map[string]bool)
	sessionsKV, sessionState, err := inventoryBucket(ctx, client, bus.SessionBucket, func(key string, entry bus.LeaderEntry) error {
		if key == kvrecords.SentinelKey || strings.HasPrefix(key, kvrecords.HoldBarrierKeyPrefix) {
			return nil
		}
		if _, err := session.DecodeEntry(key, entry.Value); err != nil {
			return fmt.Errorf("unreadable session registration %s", key)
		}
		registered[key] = true
		return nil
	})
	if err != nil {
		return report, err
	}
	mailboxes := make(map[string]bool)
	addMailbox := func(name string) {
		if name != "" {
			mailboxes[name] = true
		}
	}
	roleKV, roleState, err := inventoryBucket(ctx, client, bus.RoleClaimBucket, func(role string, entry bus.LeaderEntry) error {
		if _, controller := bus.ControllerNoticeLane(role); !controller {
			return nil
		}
		claim, err := store.DecodeRoleClaim(entry.Value)
		if err != nil {
			return fmt.Errorf("unreadable controller claim %s", role)
		}
		addMailbox(claim.HolderSessionID)
		addMailbox(claim.PreviousSessionID)
		report.Roles = append(report.Roles, historicalMailRole{role, claim.HolderSessionID, claim.PreviousSessionID, entry.Revision})
		return nil
	})
	if err != nil {
		return report, err
	}
	takeovers, err := client.HistoricalMailSubjects(ctx, before, bus.TakeoverSubjectPrefix+">")
	if err != nil {
		return report, err
	}
	for _, subject := range slices.Sorted(maps.Keys(takeovers)) {
		takeover, successor, err := client.ReadHistoricalTakeover(ctx, subject)
		if err != nil || takeover.Sequence > before.LastSequence {
			return report, fmt.Errorf("cannot verify the retained takeover %s", subject)
		}
		if _, controller := bus.ControllerNoticeLane(takeover.Record.Role); !controller {
			continue
		}
		addMailbox(takeover.Record.Previous)
		addMailbox(successor)
		report.Takeovers = append(report.Takeovers, historicalMailTakeover{subject, takeover.Sequence, successor, takeover.Record})
	}
	subjects, err := historicalInventorySubjects(ctx, client, before)
	if err != nil {
		return report, err
	}
	for name := range subjects {
		if registered[name] {
			addMailbox(name)
		}
	}

	observed := make(map[uint64]historicalMailCoordinates)
	for _, name := range slices.Sorted(maps.Keys(mailboxes)) {
		mailbox, err := scanHistoricalMailbox(ctx, client, before, name, registered[name], subjects[name], observed)
		if err != nil {
			return report, err
		}
		for _, subject := range mailbox.Subjects {
			report.MessagesExamined += subject.Examined
			report.ProvenDeliberate += uint64(len(subject.Deliberate))
			report.CanonicalFeeds += uint64(len(subject.Feeds))
		}
		report.Mailboxes = append(report.Mailboxes, mailbox)
	}
	report.KeptLanes, err = scanHistoricalKeptLanes(ctx, client, before, observed)
	if err != nil {
		return report, err
	}
	if report.MessagesExamined == 0 && len(report.KeptLanes) == 0 {
		return report, errors.New("the controller mailbox enumeration was empty")
	}
	custody, err := reconcileHistoricalMailCustody(ctx, client, before, observed)
	if err != nil {
		return report, err
	}
	var ambiguous uint64
	countDebt := func(debt *historicalMailDebt) error {
		debt.Settled = slices.DeleteFunc(debt.Settled, func(sequence uint64) bool {
			if !custody[sequence] {
				return false
			}
			debt.Ambiguous = append(debt.Ambiguous, sequence)
			return true
		})
		slices.Sort(debt.Ambiguous)
		for _, sequence := range debt.Ambiguous {
			if _, ok := custody[sequence]; !ok {
				return fmt.Errorf("Dispatch custody omitted sequence %d", sequence)
			}
		}
		ambiguous += uint64(len(debt.Ambiguous))
		report.Resolved += uint64(len(debt.Resolved))
		return nil
	}
	for i := range report.Mailboxes {
		for j := range report.Mailboxes[i].Subjects {
			if err := countDebt(&report.Mailboxes[i].Subjects[j].historicalMailDebt); err != nil {
				return report, err
			}
		}
	}
	for i := range report.KeptLanes {
		if err := countDebt(&report.KeptLanes[i].historicalMailDebt); err != nil {
			return report, err
		}
	}
	custodyRows := uint64(len(custody))
	for i := range report.Mailboxes {
		mailbox := &report.Mailboxes[i]
		if mailbox.Before == nil {
			continue
		}
		floor, err := client.ReadHistoricalMailboxFloor(ctx, before.StreamID, mailbox.Session, before.LastSequence)
		if err != nil || !reflect.DeepEqual(*mailbox.Before, floor) {
			return report, fmt.Errorf("the consumer or resume position of mailbox %s could not be verified at both boundaries", mailbox.Session)
		}
		mailbox.After = &floor
	}
	for _, snapshot := range []struct {
		bucket bus.KeyValue
		state  bus.StreamState
	}{{sessionsKV, sessionState}, {roleKV, roleState}} {
		after, err := snapshot.bucket.ReadStreamState(ctx)
		if err != nil || !after.FromLeader || !snapshot.state.Unchanged(after) {
			return report, fmt.Errorf("the %s inventory could not be verified at both boundaries", snapshot.bucket.Bucket())
		}
	}
	if after, err := client.HistoricalMailSelection(ctx, before.StreamID); err != nil || !reflect.DeepEqual(after, selection) {
		return report, errors.New("the session consumer marker could not be verified at both boundaries")
	}
	after, err := client.HistoricalMailInventoryBoundary(ctx)
	if err != nil || before != after {
		return report, errors.New("the notification stream could not be verified at both boundaries")
	}
	report.Status, report.Scope, report.StreamID = "complete", historicalMailInventoryScope, before.StreamID
	report.Before, report.After = &before, &after
	report.Ambiguous, report.Registered = &ambiguous, len(registered)
	report.CustodyRows = &custodyRows
	return report, nil
}

func inventoryBucket(ctx context.Context, client *bus.Client, bucket string, entry func(string, bus.LeaderEntry) error) (bus.KeyValue, bus.StreamState, error) {
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bucket)
	if err != nil {
		return kv, bus.StreamState{}, fmt.Errorf("open %s: %w", bucket, err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil || !state.FromLeader || state.Created.IsZero() {
		return kv, state, fmt.Errorf("cannot bind the %s leader's inventory", bucket)
	}
	keys, err := kv.StoredKeys(ctx, ">", state.LastSeq)
	if err != nil {
		return kv, state, err
	}
	slices.Sort(keys)
	for _, key := range keys {
		got, err := kv.ReadFromLeader(ctx, key)
		if err != nil || got.Kind == bus.LeaderAbsent || got.Revision > state.LastSeq {
			return kv, state, fmt.Errorf("cannot verify %s key %s at the listed boundary", bucket, key)
		}
		if got.Kind == bus.LeaderPut {
			if err := entry(key, got); err != nil {
				return kv, state, err
			}
		}
	}
	return kv, state, nil
}

func historicalInventorySubjects(ctx context.Context, client *bus.Client, boundary bus.HistoricalMailBoundary) (map[string]map[string]uint64, error) {
	mailboxes := make(map[string]map[string]uint64)
	prefixes := append(contracts.PerSessionFormPrefixes(), contracts.AgentTopicPrefix, native.SessionMailboxPrefix)
	for _, prefix := range prefixes {
		counts, err := client.HistoricalMailSubjects(ctx, boundary, prefix+">")
		if err != nil {
			return nil, err
		}
		for subject, count := range counts {
			name, ok := bus.HistoricalDirectMailboxSession(subject)
			if !ok {
				return nil, fmt.Errorf("the retained mailbox subject %s names no session", subject)
			}
			if mailboxes[name] == nil {
				mailboxes[name] = make(map[string]uint64)
			}
			mailboxes[name][subject] = count
		}
	}
	return mailboxes, nil
}

type historicalMailCustodyPage struct {
	Rows         *[]bus.ControllerHistoricalMailListRow `json:"rows"`
	Total        *uint64                                `json:"total"`
	NextSequence uint64                                 `json:"next_sequence"`
	Unknown      bool                                   `json:"unknown"`
}

func reconcileHistoricalMailCustody(ctx context.Context, client *bus.Client, boundary bus.HistoricalMailBoundary, observed map[uint64]historicalMailCoordinates) (map[uint64]bool, error) {
	quarantines := make(map[uint64]bool)
	request := bus.ControllerHistoricalMailListRequest{StreamID: boundary.StreamID, StreamEpoch: boundary.StreamEpoch}
	var total uint64
	for {
		page, err := bus.ControllerDeliveryRequest[historicalMailCustodyPage](ctx, client, bus.ControllerHistoricalMailListOperation, request)
		if err != nil {
			return nil, fmt.Errorf("read outstanding Dispatch mail custody: %w", err)
		}
		if page.Unknown {
			return nil, errors.New("Dispatch holds mail custody outside the verified notification stream generation")
		}
		if page.Total == nil || page.Rows == nil {
			return nil, errors.New("Dispatch omitted the historical mail custody count or page")
		}
		rows := *page.Rows
		if request.AfterSequence == 0 {
			total = *page.Total
		}
		if *page.Total != total || uint64(len(quarantines)+len(rows)) > total {
			return nil, errors.New("the Dispatch mail custody population changed between pages")
		}
		last := request.AfterSequence
		for _, row := range rows {
			if row.Sequence <= last || row.Sequence > boundary.LastSequence {
				return nil, errors.New("Dispatch returned an invalid historical mail custody page")
			}
			copy, ok := observed[row.Sequence]
			if !ok || copy.subject != row.Subject || !copy.storedAt.Equal(row.StoredAt) {
				return nil, fmt.Errorf("Dispatch custody has no matching retained copy at sequence %d", row.Sequence)
			}
			quarantines[row.Sequence], last = row.Quarantined, row.Sequence
		}
		if page.NextSequence == 0 && uint64(len(quarantines)) == total {
			return quarantines, nil
		}
		if len(rows) == 0 || page.NextSequence != last || uint64(len(quarantines)) >= total {
			return nil, errors.New("Dispatch omitted a historical mail custody page")
		}
		request.AfterSequence = last
	}
}

func scanHistoricalMailbox(ctx context.Context, client *bus.Client, boundary bus.HistoricalMailBoundary, name string, registered bool, counts map[string]uint64, observed map[uint64]historicalMailCoordinates) (historicalMailMailbox, error) {
	mailbox := historicalMailMailbox{Session: name, Registered: registered, Subjects: []historicalMailSubject{}}
	if _, valid := bus.SessionConsumerName(name); !valid {
		return mailbox, fmt.Errorf("invalid session in controller mailbox inventory: %q", name)
	}
	if len(counts) == 0 {
		return mailbox, nil
	}
	floor, err := client.ReadHistoricalMailboxFloor(ctx, boundary.StreamID, name, boundary.LastSequence)
	if err != nil {
		return mailbox, fmt.Errorf("read the position of controller mailbox %s: %w", name, err)
	}
	mailbox.Before = &floor
	for _, subject := range slices.Sorted(maps.Keys(counts)) {
		row := historicalMailSubject{Subject: subject}
		err := scanInventorySubject(ctx, client, boundary, subject, counts[subject], func(stored bus.StoredMessage) error {
			if row.Examined == 0 {
				row.First = stored.Sequence
			}
			row.Last = stored.Sequence
			row.Examined++
			item, _ := listenerwire.DecodeDeliveryEnvelope(stored.Data)
			if _, canonical := bus.ControllerFeedOf(item); canonical {
				row.Feeds = append(row.Feeds, stored.Sequence)
				return nil
			}
			var header nats.Header
			if len(stored.HeaderBlock) != 0 {
				header, _ = nats.DecodeHeadersMsg(stored.HeaderBlock)
			}
			mail, historical, err := bus.ReadHistoricalDispatchMail(subject, stored.Data, header)
			if err != nil {
				return fmt.Errorf("cannot classify mailbox %s at sequence %d", subject, stored.Sequence)
			}
			if !historical {
				return nil
			}
			if mail.Deliberate {
				row.Deliberate = append(row.Deliberate, stored.Sequence)
				return nil
			}
			req := bus.ControllerHistoricalMailRequest{SessionID: name, StreamID: boundary.StreamID, Sequence: stored.Sequence}
			settled := floor.Covers(subject, stored.Sequence) && stored.Sequence <= floor.AckFloor
			return recordHistoricalInventoryDebt(ctx, client, boundary, req, stored, settled, &row.historicalMailDebt, observed)
		})
		if err != nil {
			return mailbox, err
		}
		mailbox.Subjects = append(mailbox.Subjects, row)
	}
	return mailbox, nil
}

func scanInventorySubject(ctx context.Context, client *bus.Client, boundary bus.HistoricalMailBoundary, subject string, count uint64, read func(bus.StoredMessage) error) error {
	if !bus.ConcreteSubject(subject) {
		return fmt.Errorf("cannot read the non-concrete stored subject %s", subject)
	}
	from := max(1, boundary.FirstSequence)
	for range count {
		stored, err := client.NextStoredMessage(ctx, subject, from)
		if err != nil || stored.Subject != subject || stored.Sequence < from || stored.Sequence > boundary.LastSequence || stored.Time.IsZero() {
			return fmt.Errorf("cannot verify all %d copies of %s through sequence %d: %v", count, subject, boundary.LastSequence, err)
		}
		if err := read(stored); err != nil {
			return err
		}
		from = stored.Sequence + 1
	}
	return nil
}

func scanHistoricalKeptLanes(ctx context.Context, client *bus.Client, boundary bus.HistoricalMailBoundary, observed map[uint64]historicalMailCoordinates) ([]historicalMailKeptLane, error) {
	counts, err := client.HistoricalMailSubjects(ctx, boundary, bus.KeptRoleSubjectPrefix+">")
	if err != nil {
		return nil, err
	}
	variants, err := client.HistoricalMailSubjects(ctx, boundary, bus.KeptRoleForSubjects(">"))
	if err != nil {
		return nil, err
	}
	maps.Copy(counts, variants)
	var lanes []historicalMailKeptLane
	for _, subject := range slices.Sorted(maps.Keys(counts)) {
		lane, ok := keptLaneOf(subject)
		if !ok || lane.subject() != subject {
			return nil, fmt.Errorf("unrecognized kept lane %s", subject)
		}
		if _, controller := bus.ControllerNoticeLane(lane.role); !controller {
			continue
		}
		cursor, err := client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
		if err != nil || cursor.Sequence > boundary.LastSequence {
			return nil, fmt.Errorf("cannot verify the kept-role cursor for %s", subject)
		}
		row := historicalMailKeptLane{Role: lane.role, Subject: subject, CursorSubject: lane.cursorSubject(), Cursor: cursor.Sequence, Finished: cursor.Cursor.Kept}
		err = scanInventorySubject(ctx, client, boundary, subject, counts[subject], func(stored bus.StoredMessage) error {
			row.Examined++
			_, historical, err := bus.ReadHistoricalKeptDispatchMail(subject, stored.Data)
			if err != nil {
				return fmt.Errorf("cannot classify kept lane %s at sequence %d: %w", subject, stored.Sequence, err)
			}
			if !historical {
				return nil
			}
			req := bus.ControllerHistoricalMailRequest{Role: lane.role, StreamID: boundary.StreamID, Sequence: stored.Sequence}
			return recordHistoricalInventoryDebt(ctx, client, boundary, req, stored, cursor.Cursor.Finished(stored.Sequence), &row.historicalMailDebt, observed)
		})
		if err != nil {
			return nil, err
		}
		lanes = append(lanes, row)
	}
	return lanes, nil
}

func recordHistoricalInventoryDebt(ctx context.Context, client *bus.Client, boundary bus.HistoricalMailBoundary, req bus.ControllerHistoricalMailRequest, stored bus.StoredMessage, settled bool, debt *historicalMailDebt, observed map[uint64]historicalMailCoordinates) error {
	if settled {
		debt.Settled = append(debt.Settled, stored.Sequence)
	} else {
		answer, err := bus.ControllerDeliveryRequest[bus.ControllerHistoricalMailAnswer](ctx, client, bus.ControllerHistoricalMailOperation, req)
		if err != nil {
			return fmt.Errorf("cannot record %s at sequence %d in Dispatch custody: %w", stored.Subject, stored.Sequence, err)
		}
		if !answer.Recorded {
			return fmt.Errorf("Dispatch did not confirm custody of %s at sequence %d", stored.Subject, stored.Sequence)
		}
		if replacement := answer.DeliveredSequence; replacement != 0 {
			if replacement <= stored.Sequence || replacement > boundary.LastSequence {
				return fmt.Errorf("the replacement of %s sequence %d is outside the inventory boundary", stored.Subject, stored.Sequence)
			}
			debt.Resolved = append(debt.Resolved, historicalMailResolution{stored.Sequence, replacement})
			return nil
		}
		debt.Ambiguous = append(debt.Ambiguous, stored.Sequence)
	}
	observed[stored.Sequence] = historicalMailCoordinates{stored.Subject, stored.Time}
	return nil
}
