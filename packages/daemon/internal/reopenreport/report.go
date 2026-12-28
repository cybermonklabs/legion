package reopenreport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type Reader interface {
	Artifacts(ctx context.Context, key string) ([]dispatch.Artifact, error)
	EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error)
	DocumentVersion(ctx context.Context, artifactID string, version int) (string, error)
	ArtifactChanges(ctx context.Context, artifactID string, from, to int) (dispatch.ArtifactChanges, error)
	PlanDocument(ctx context.Context, artifactID string, version int) (dispatch.DocumentVersion, error)
}

type Category string

const (
	ChecksWritten    Category = "checks_written"
	RequestWithdrawn Category = "request_withdrawn"
	NotFollowed      Category = "instruction_not_followed"
	Pending          Category = "pending"
	NotAssessable    Category = "not_assessable"
)

var Categories = []Category{ChecksWritten, RequestWithdrawn, NotFollowed, Pending, NotAssessable}

func (c Category) Assessed() bool {
	return c == ChecksWritten || c == RequestWithdrawn || c == NotFollowed
}

type Row struct {
	Issue      string
	Category   Category
	Start      *Mark
	Change     uint64
	End        *End
	Versions   []Version
	Withdrawal *Withdrawal
	Unread     []string
}

type Mark struct {
	Seq int64
	At  time.Time
}

type End struct {
	PullRequest int
	Seq         int64
	At          time.Time
}

type Version struct {
	Number int
	Seq    int64
	Actor  dispatch.Actor
	At     time.Time
	Checks []dispatch.BlockChange
}

func (v Version) wroteChecks() bool {
	return slices.ContainsFunc(v.Checks, func(check dispatch.BlockChange) bool { return check.Change != dispatch.ChangeRemoved })
}

type Withdrawal struct {
	Request int64
	Reason  string
	At      time.Time
}

func Read(ctx context.Context, reader Reader, key string) Row {
	row := Row{Issue: key}
	row.read(ctx, reader)
	row.Category = row.category()
	return row
}

func (r *Row) category() Category {
	switch {
	case len(r.Unread) > 0:
		return NotAssessable
	case r.End == nil:
		return Pending
	case slices.ContainsFunc(r.Versions, Version.wroteChecks):
		return ChecksWritten
	case r.Withdrawal != nil:
		return RequestWithdrawn
	}
	return NotFollowed
}

func (r *Row) unread(format string, a ...any) {
	r.Unread = append(r.Unread, fmt.Sprintf(format, a...))
}

func (r *Row) read(ctx context.Context, reader Reader) {
	artifacts, err := reader.Artifacts(ctx, r.Issue)
	if err != nil {
		r.unread("the issue's documents: %v", err)
		return
	}
	var closeWait, verification string
	for _, artifact := range artifacts {
		switch {
		case artifact.Slug == record.CloseWaitDocumentSlug:
			closeWait = artifact.ID
		case artifact.Role == dispatch.ArtifactRoleVerification:
			verification = artifact.ID
		}
	}
	if closeWait == "" {
		r.unread("the issue holds no %s, where the daemon writes each change's end", record.CloseWaitDocumentName)
		return
	}
	raw, err := reader.EventsAfter(ctx, r.Issue, 0)
	if err != nil {
		r.unread("the issue's events: %v", err)
		return
	}
	log := r.readLog(raw, closeWait, verification)
	opened, known := r.readChange(ctx, reader, closeWait, log)
	if opened == nil {
		return
	}
	for _, todo := range log.todos {
		if todo.Seq < opened.Seq {
			r.Start = &todo
		}
	}
	if r.Start == nil {
		r.unread("no event moved the issue to todo before version %d of %s named change %d open", opened.number, record.CloseWaitDocumentName, r.Change)
		return
	}
	if known {
		r.readVersions(ctx, reader, verification, log.verifications)
	}
}

const todoStatus = "todo"

type logEvent struct {
	Seq   int64  `json:"seq"`
	Type  string `json:"type"`
	Actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

type documentVersion struct {
	number int
	Mark
	actor dispatch.Actor
}

type issueLog struct {
	todos         []Mark
	dones         []Mark
	waits         []documentVersion
	verifications []documentVersion
}

func (r *Row) readLog(raw []json.RawMessage, closeWait, verification string) issueLog {
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(r.Issue)}
	var log issueLog
	status := ""
	var done *Mark
	for _, message := range raw {
		var event logEvent
		if err := json.Unmarshal(message, &event); err != nil {
			r.unread("an event of the issue's log: %v", err)
			continue
		}
		mark := Mark{Seq: event.Seq, At: event.CreatedAt.UTC()}
		actor := dispatch.Actor{Kind: event.Actor.Kind, ID: event.Actor.ID}
		switch {
		case intake.IsIssueEvent(event.Type):
			var issue struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(event.Payload, &issue); err != nil || issue.Status == "" {
				r.unread("event %d (%s) names no status", event.Seq, event.Type)
				continue
			}
			if done != nil && issue.Status != record.DoneStatus {
				if actor != daemon || issue.Status == todoStatus {
					log.dones = append(log.dones, *done)
				}
				done = nil
			}
			switch {
			case issue.Status == todoStatus && status != todoStatus:
				log.todos = append(log.todos, mark)
			case issue.Status == record.DoneStatus && status != record.DoneStatus:
				done = &mark
			}
			status = issue.Status
		case event.Type == "artifact.created" || event.Type == "artifact.version":
			document, number, err := versionOf(event, closeWait, verification)
			if err != nil {
				r.unread("event %d (%s): %v", event.Seq, event.Type, err)
				continue
			}
			version := documentVersion{number: number, Mark: mark, actor: actor}
			switch {
			case document == closeWait && actor == daemon:
				log.waits = append(log.waits, version)
			case document == verification && actor != daemon:
				log.verifications = append(log.verifications, version)
			}
		}
	}
	if done != nil {
		log.dones = append(log.dones, *done)
	}
	return log
}

func versionOf(event logEvent, closeWait, verification string) (string, int, error) {
	var document string
	var number int
	if event.Type == "artifact.created" {
		var created struct {
			Artifact struct {
				ID       string `json:"id"`
				Versions []struct {
					Number int `json:"number"`
				} `json:"versions"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(event.Payload, &created); err != nil {
			return "", 0, err
		}
		document = created.Artifact.ID
		if len(created.Artifact.Versions) > 0 {
			number = created.Artifact.Versions[0].Number
		}
	} else {
		var version struct {
			ArtifactID string `json:"artifact_id"`
			Version    struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		if err := json.Unmarshal(event.Payload, &version); err != nil {
			return "", 0, err
		}
		document, number = version.ArtifactID, version.Version.Number
	}
	switch {
	case document == "":
		return "", 0, errors.New("it names no document")
	case document != closeWait && (verification == "" || document != verification):
		return "", 0, nil
	case number <= 0:
		return "", 0, fmt.Errorf("it names no version of document %s", document)
	}
	return document, number, nil
}

func (r *Row) readChange(ctx context.Context, reader Reader, closeWait string, log issueLog) (*documentVersion, bool) {
	waits := log.waits
	parsed := make([]*record.CloseWaitVersion, len(waits))
	read := func(i int) *record.CloseWaitVersion {
		if parsed[i] != nil {
			return parsed[i]
		}
		markdown, err := reader.DocumentVersion(ctx, closeWait, waits[i].number)
		if err != nil {
			r.unread("version %d of %s: %v", waits[i].number, record.CloseWaitDocumentName, err)
			return nil
		}
		version, err := record.ParseCloseWaitDocument(markdown)
		if err != nil {
			r.unread("version %d of %s: %v", waits[i].number, record.CloseWaitDocumentName, err)
			return nil
		}
		parsed[i] = &version
		return parsed[i]
	}
	last := -1
	for i := len(waits) - 1; i >= 0 && last < 0; i-- {
		version := read(i)
		if version == nil {
			return nil, false
		}
		if change := version.NextChange; change != nil && slices.ContainsFunc(change.Reasons, isRequest) {
			last = i
		}
	}
	if last < 0 {
		r.unread("no version of %s names a change that carries a request", record.CloseWaitDocumentName)
		return nil, false
	}
	r.Change = parsed[last].NextChange.Generation
	first := last
	for first > 0 {
		version := read(first - 1)
		if version == nil {
			return nil, false
		}
		if version.NextChange == nil || version.NextChange.Generation != r.Change {
			break
		}
		first--
	}
	after := last + 1
	for after < len(waits) && parsed[after].NextChange != nil && parsed[after].NextChange.Generation == r.Change {
		after++
	}
	requests := map[int64]bool{}
	for _, version := range parsed[first : last+1] {
		for _, reason := range version.NextChange.Reasons {
			if isRequest(reason) {
				requests[reason.ID] = true
			}
		}
	}
	for _, version := range parsed[first:min(after+1, len(waits))] {
		for _, withdrawn := range version.Withdrawn {
			if withdrawn.Kind == record.DefectKindRequest && requests[withdrawn.ID] && r.Withdrawal == nil {
				r.Withdrawal = &Withdrawal{Request: withdrawn.ID, Reason: withdrawn.Reason, At: withdrawn.At}
			}
		}
	}
	if after < len(waits) {
		if ended := parsed[after].Ended; ended != nil && ended.Generation == r.Change {
			r.End = &End{PullRequest: ended.PullRequest, At: ended.At}
			return &waits[first], true
		}
	}
	for _, done := range log.dones {
		if done.Seq > waits[after-1].Seq && (after == len(waits) || done.Seq < waits[after].Seq) {
			r.End = &End{Seq: done.Seq, At: done.At}
			return &waits[first], true
		}
	}
	if after == len(waits) {
		return &waits[first], true
	}
	r.unread("version %d of %s no longer names change %d open, and names no end of it", waits[after].number, record.CloseWaitDocumentName, r.Change)
	return &waits[first], false
}

func isRequest(reason record.WaitReason) bool {
	return reason.Kind == record.DefectKindRequest
}

func (r *Row) readVersions(ctx context.Context, reader Reader, verification string, versions []documentVersion) {
	for _, version := range versions {
		if version.Seq <= r.Start.Seq {
			continue
		}
		switch {
		case r.End == nil:
		case r.End.Seq > 0:
			if version.Seq > r.End.Seq {
				continue
			}
		default:
			if !version.At.Before(r.End.At.Add(time.Second)) {
				continue
			}
			if !version.At.Before(r.End.At) {
				r.unread("version %d of the Verification document and the change's end fall in one second, so their order is not known", version.number)
				continue
			}
		}
		checks, err := checksOf(ctx, reader, verification, version.number)
		if err != nil {
			r.unread("version %d of the Verification document: %v", version.number, err)
			continue
		}
		r.Versions = append(r.Versions, Version{Number: version.number, Seq: version.Seq, Actor: version.actor, At: version.At, Checks: checks})
	}
}

func checksOf(ctx context.Context, reader Reader, verification string, number int) ([]dispatch.BlockChange, error) {
	var checks []dispatch.BlockChange
	if number == 1 {
		document, err := reader.PlanDocument(ctx, verification, 1)
		if err != nil {
			return nil, err
		}
		for _, block := range document.Blocks {
			if block.Type == record.CheckBlockType {
				checks = append(checks, dispatch.BlockChange{ID: block.ID, Type: block.Type, Change: dispatch.ChangeAdded})
			}
		}
		return checks, nil
	}
	changes, err := reader.ArtifactChanges(ctx, verification, number-1, number)
	if err != nil {
		return nil, err
	}
	for _, block := range changes.Blocks {
		if block.Type == record.CheckBlockType {
			checks = append(checks, block)
		}
	}
	return checks, nil
}

type Total struct {
	Category Category
	Issues   []string
}

func Totals(rows []Row) []Total {
	totals := make([]Total, len(Categories))
	for i, category := range Categories {
		totals[i] = Total{Category: category, Issues: []string{}}
	}
	for _, row := range rows {
		if i := slices.Index(Categories, row.Category); i >= 0 {
			totals[i].Issues = append(totals[i].Issues, row.Issue)
		}
	}
	return totals
}
