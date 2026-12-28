package record

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type GatedStepsPublish struct {
	Project string       `json:"project"`
	Steps   []DesignStep `json:"steps"`
}

func (GatedStepsPublish) OutboxKind() OutboxKind { return OutboxKindGatedStepsPublish }

type ProjectControllerPublish struct{}

func (ProjectControllerPublish) OutboxKind() OutboxKind { return OutboxKindProjectControllerPublish }

type DesignGatesPublish struct {
	Issue string               `json:"issue"`
	Gates []DesignGateDocument `json:"gates"`
	Open  *bool                `json:"open"`
}

type DesignGateDocument struct {
	Step       DesignStep `json:"step"`
	ArtifactID string     `json:"artifactId"`
	Holds      *bool      `json:"holds"`
}

func (DesignGatesPublish) OutboxKind() OutboxKind { return OutboxKindDesignGatesPublish }

type DesignNewsReconcile struct{}

func (DesignNewsReconcile) OutboxKind() OutboxKind { return OutboxKindDesignChanges }

type RoleHoldersPublish struct {
	Issue    string                  `json:"issue"`
	Failures []supervise.RoleFailure `json:"failures,omitempty"`
}

func (RoleHoldersPublish) OutboxKind() OutboxKind { return OutboxKindRoleHoldersPublish }

type StateChange stateevent.Change

func (StateChange) OutboxKind() OutboxKind { return OutboxKindStateChange }

type StateField = stateevent.Field

const (
	StateFieldPhase      = stateevent.FieldPhase
	StateFieldTree       = stateevent.FieldTree
	StateFieldSlot       = stateevent.FieldSlot
	StateFieldWaitingOn  = stateevent.FieldWaitingOn
	StateFieldClaim      = stateevent.FieldClaim
	StateFieldStepRole   = stateevent.FieldStepRole
	StateFieldDesignGate = stateevent.FieldDesignGate
)

type StateFieldChange = stateevent.FieldChange

type StateAdmission stateevent.Admission

func (StateAdmission) OutboxKind() OutboxKind { return OutboxKindStateAdmission }

type StateBoot stateevent.Boot

func (StateBoot) OutboxKind() OutboxKind { return OutboxKindStateBoot }

type StepRecord struct {
	ID          string        `json:"id"`
	Task        string        `json:"task"`
	Step        int           `json:"step"`
	Kind        string        `json:"kind"`
	Role        string        `json:"role"`
	Type        string        `json:"type"`
	Agent       string        `json:"agent"`
	Generation  uint64        `json:"generation"`
	Reportable  bool          `json:"reportable,omitempty"`
	Session     *string       `json:"session,omitempty"`
	Model       *string       `json:"model,omitempty"`
	SetModel    *string       `json:"set_model,omitempty"`
	Answers     *[]ModelCalls `json:"answers,omitempty"`
	Profile     *string       `json:"profile,omitempty"`
	StartedAt   *time.Time    `json:"started_at,omitempty"`
	EndedAt     *time.Time    `json:"ended_at,omitempty"`
	Result      *string       `json:"result,omitempty"`
	ReturnedTo  *int          `json:"returned_to,omitempty"`
	Report      *string       `json:"report,omitempty"`
	StartCommit *string       `json:"startCommit,omitempty"`
	EndCommit   *string       `json:"endCommit,omitempty"`
	*PlanRating
	*StepExperiment
	*StepPullRequest
}

type PlanRating struct {
	Rating int    `json:"rating"`
	Reason string `json:"rating_reason"`
}

type ModelCalls struct {
	Model string `json:"model"`
	Calls uint64 `json:"calls"`
}

type StepExperiment struct {
	Experiment string `json:"experiment"`
	Variant    string `json:"variant"`
}

type StepPullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"pull_request"`
}

func (StepRecord) OutboxKind() OutboxKind { return OutboxKindStepRecord }

type PlanRecord struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Source     string `json:"source"`
	*PlanDocument
	Tasks []PlanRecordTask `json:"tasks"`
}

type PlanDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

type PlanRecordTask struct {
	ID        string          `json:"id"`
	BlockID   string          `json:"block_id,omitempty"`
	Steps     []string        `json:"steps"`
	Needs     *[]string       `json:"needs,omitempty"`
	Attesters *[]PlanAttester `json:"attesters,omitempty"`
}

type PlanAttester struct {
	Task  string `json:"task"`
	Place int    `json:"place"`
}

func (PlanRecord) OutboxKind() OutboxKind { return OutboxKindPlanRecord }

type AttestationRecord struct {
	Generation      uint64 `json:"generation"`
	Task            string `json:"task"`
	Attester        string `json:"attester"`
	TaskBlockID     string `json:"task_block_id,omitempty"`
	AttesterBlockID string `json:"attester_block_id,omitempty"`
	Place           int    `json:"place"`
	Step            string `json:"step"`
	Entry           int64  `json:"entry"`
	Attempt         int    `json:"attempt"`
	SourceHead      string `json:"source_head"`
	ReadHead        string `json:"read_head"`
	Verdict         string `json:"verdict"`
	Report          string `json:"report,omitempty"`
}

func (AttestationRecord) OutboxKind() OutboxKind { return OutboxKindAttestationRecord }

type TaskLaunchExecution workerevent.TaskLaunchExecution

func (TaskLaunchExecution) OutboxKind() OutboxKind { return OutboxKindTaskLaunchExecution }

func answersHold(answers *[]ModelCalls) error {
	if answers == nil {
		return nil
	}
	if *answers == nil {
		return fmt.Errorf("a step record's answers point to no list: a step with no call states an empty list")
	}
	fault, at := CheckAnswers(*answers)
	switch fault {
	case steprecord.AnswersHold:
		return nil
	case steprecord.AnswersTooMany:
		return fmt.Errorf("a step record's answers hold %d entries, more than the %d a step record holds", len(*answers), steprecord.AnswersMax)
	case steprecord.AnswerModelForm:
		return fmt.Errorf("a step record's answers entry %d names %q, which is not an agent's text Dispatch takes", at+1, (*answers)[at].Model)
	case steprecord.AnswerNoCall:
		return fmt.Errorf("a step record's answers entry %d (%s) has %d calls: a model that answered has 1 or more", at+1, (*answers)[at].Model, (*answers)[at].Calls)
	case steprecord.AnswerModelTwice:
		return fmt.Errorf("a step record's answers name %s twice: each model is listed once with all its calls", (*answers)[at].Model)
	default:
		return fmt.Errorf("a step record's answers break rule %d of a step record's answers, which this daemon does not know", fault)
	}
}

func CheckAnswers(answers []ModelCalls) (steprecord.AnswersFault, int) {
	return steprecord.CheckAnswers(answers, func(answer ModelCalls) (string, int64) { return answer.Model, int64(answer.Calls) })
}

type CloseRead struct {
	Generation uint64 `json:"generation"`
}

func (CloseRead) OutboxKind() OutboxKind { return OutboxKindCloseRead }

type CloseWaitPublish struct {
	Generation uint64 `json:"generation"`
}

func (CloseWaitPublish) OutboxKind() OutboxKind { return OutboxKindCloseWaitPublish }

type MergeRead struct {
	Issue      string            `json:"issue"`
	Generation uint64            `json:"generation"`
	Requester  claim.Role        `json:"requester"`
	Request    string            `json:"request"`
	Person     string            `json:"person,omitempty"`
	Progress   MergeReadProgress `json:"progress"`
	ToldAt     time.Time         `json:"toldAt,omitzero"`
}

func (MergeRead) OutboxKind() OutboxKind { return OutboxKindMergeRead }

const (
	MergeReadStageLinks      = "links"
	MergeReadStageResults    = "results"
	MergeReadStageBases      = "bases"
	MergeReadStageCandidates = "candidates"
	MergeReadStageMetadata   = "metadata"
)

const (
	MergeReadStateUnread  = "unread"
	MergeReadStateStopped = "stopped"
)

const MergeReadMaxFailures = 3

type MergeReadProgress struct {
	Stage         string               `json:"stage,omitempty"`
	State         string               `json:"state,omitempty"`
	Cursor        string               `json:"cursor,omitempty"`
	Resolved      string               `json:"resolved,omitempty"`
	Bases         []MergeReadBase      `json:"bases,omitempty"`
	Candidates    []MergeReadCandidate `json:"candidates,omitempty"`
	Attempts      int                  `json:"attempts,omitempty"`
	Failures      int                  `json:"failures,omitempty"`
	Cause         string               `json:"cause,omitempty"`
	RetryAt       time.Time            `json:"retryAt,omitzero"`
	Reserved      bool                 `json:"reserved,omitempty"`
	Uncertain     int                  `json:"uncertain,omitempty"`
	MetadataReads int                  `json:"metadataReads,omitempty"`
	Refreshes     int                  `json:"refreshes,omitempty"`
	RefreshesRead int                  `json:"refreshesRead,omitempty"`
}

func (p MergeReadProgress) RefreshAsked() bool { return p.Refreshes > p.RefreshesRead }

const (
	MergeReadSourceResults    = "results"
	MergeReadSourceProduction = "production"
)

const (
	MergeReadSourceLink     = "link"
	MergeReadSourceCleared  = "cleared"
	MergeReadSourceRetained = "retained"
)

type MergeReadBase struct {
	Repo   string `json:"repo"`
	SHA    string `json:"sha"`
	Source string `json:"source"`
	Done   bool   `json:"done,omitempty"`
}

type MergeReadCandidate struct {
	Repo   string           `json:"repo"`
	Number int              `json:"number"`
	Source string           `json:"source"`
	Answer *MergeReadAnswer `json:"answer,omitempty"`
}

type MergeReadAnswer struct {
	Merged   bool      `json:"merged"`
	Names    bool      `json:"names"`
	Head     string    `json:"head,omitempty"`
	SHA      string    `json:"sha,omitempty"`
	Base     string    `json:"base,omitempty"`
	MergedAt time.Time `json:"mergedAt,omitzero"`
}

func validMergeRead(issue string, value MergeRead) error {
	switch {
	case value.Issue == "" || value.Issue != issue:
		return fmt.Errorf("a merge read names its row's issue %s. It names %q", issue, value.Issue)
	case value.Generation == 0:
		return fmt.Errorf("a merge read names the generation its request was taken at")
	case !slices.Contains(mergeReadRequesters, value.Requester):
		return fmt.Errorf("a merge read's request was asked by a person, the controller or an architect, not %q", value.Requester)
	case strings.TrimSpace(value.Request) == "":
		return fmt.Errorf("a merge read carries the text of the request it waits on")
	case value.Person != "" && value.Requester != RequesterPerson:
		return fmt.Errorf("a merge read names the person who asked only for a request of a person, not one of %s", value.Requester)
	}
	return validMergeReadProgress(value.Progress)
}

func validMergeReadProgress(progress MergeReadProgress) error {
	stages := []string{"", MergeReadStageLinks, MergeReadStageResults, MergeReadStageBases, MergeReadStageCandidates, MergeReadStageMetadata}
	switch {
	case !slices.Contains(stages, progress.Stage):
		return fmt.Errorf("a merge read stands at no stage it runs: %q", progress.Stage)
	case !slices.Contains([]string{"", MergeReadStateUnread, MergeReadStateStopped}, progress.State):
		return fmt.Errorf("a merge read is in no state it knows: %q", progress.State)
	case progress.Failures < 0 || progress.Failures > MergeReadMaxFailures:
		return fmt.Errorf("a merge read's stage counts %d failed attempts, not 0 to %d", progress.Failures, MergeReadMaxFailures)
	case progress.Attempts < 0 || progress.Uncertain < 0 || progress.MetadataReads < 0:
		return fmt.Errorf("a merge read counts no attempt below zero")
	}
	for _, base := range progress.Bases {
		if base.Repo == "" || base.SHA == "" || !slices.Contains([]string{MergeReadSourceResults, MergeReadSourceProduction}, base.Source) {
			return fmt.Errorf("a merge read's base names its repository, its merge commit and its source, results or production. It names %q, %q and %q",
				base.Repo, base.SHA, base.Source)
		}
	}
	sources := []string{MergeReadSourceLink, MergeReadSourceCleared, MergeReadSourceRetained, MergeReadSourceProduction, MergeReadSourceResults}
	for _, candidate := range progress.Candidates {
		if candidate.Repo == "" || candidate.Number <= 0 || !slices.Contains(sources, candidate.Source) {
			return fmt.Errorf("a merge read's candidate names its repository, a pull request number above 0 and a source it knows. It names %q, #%d and %q",
				candidate.Repo, candidate.Number, candidate.Source)
		}
	}
	return nil
}
