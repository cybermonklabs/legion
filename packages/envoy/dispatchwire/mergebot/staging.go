package mergebot

import "time"

// MergeBotStagingV2 is one staging. TestedAt is merge_bot_stagings.tested_at as stored: the
// database time at which the bot stored a passed or lands verdict, null where it stored none,
// including a passed or lands staging that an earlier build ended without it.
type MergeBotStagingV2 struct {
	ID        string                    `json:"id"`
	GroupID   string                    `json:"group_id"`
	HalfOf    *string                   `json:"half_of"`
	BaseSHA   string                    `json:"base_sha"`
	SHA       string                    `json:"sha"`
	Tree      string                    `json:"tree"`
	StartedAt time.Time                 `json:"started_at"`
	EndedAt   *time.Time                `json:"ended_at"`
	TestedAt  *time.Time                `json:"tested_at"`
	Verdict   string                    `json:"verdict"`
	Members   []MergeBotMemberV2        `json:"members" nullable:"false"`
	Pushes    []MergeBotStagingPushV2   `json:"pushes" nullable:"false"`
	Cancels   []MergeBotStagingCancelV2 `json:"cancels" nullable:"false"`
	Retried   []string                  `json:"retried" nullable:"false"`
	Left      []MergeBotStagingLeftV2   `json:"left" nullable:"false"`
	Tester    string                    `json:"tester" enum:"github,build"`
	MainRuns  []MergeBotMainRunV2       `json:"main_runs,omitzero" nullable:"false"`
}

// MergeBotStagingPushV2 is one push of a staging. CompletedAt is the database time at which the bot
// first saw the push's GitHub run end, null before that, for a push whose lost work the bot stored
// first, and for a build-service push, whose end is its build result's recorded_at. TimedOut is the
// jobs of the run that GitHub ended at their time limit, stored with the run's end, empty where the
// bot stored none. Cancel is the push's stored lost work, null where the bot stored none.
type MergeBotStagingPushV2 struct {
	N           int                          `json:"n"`
	Ref         string                       `json:"ref"`
	Reason      string                       `json:"reason" enum:"first,outside_cancel,runs_again,retry"`
	IntendedAt  time.Time                    `json:"intended_at"`
	SentAt      *time.Time                   `json:"sent_at"`
	CompletedAt *time.Time                   `json:"completed_at"`
	Run         int64                        `json:"run"`
	RunURL      string                       `json:"run_url"`
	Retry       []MergeBotRetryPairV2        `json:"retry" nullable:"false"`
	BaseRuns    []BaseRun                    `json:"base_runs" nullable:"false"`
	TimedOut    []string                     `json:"timed_out" nullable:"false"`
	Cancel      *MergeBotStagingPushCancelV2 `json:"cancel"`
	Build       *MergeBotBuildRunV2          `json:"build,omitempty"`
}

// MergeBotStagingPushCancelV2 is the lost work the bot stored for a push. Reason is the reason of
// the push after it as stored, null where an earlier build stored the lost work with no reason.
// Named is the pull requests that the departures of a third such end name, as stored: null where
// Dispatch stored none (not known), empty where it stored an empty list (names none). Works is each
// lost work, ordered by work.
type MergeBotStagingPushCancelV2 struct {
	Reason *string                           `json:"reason"`
	Named  []int                             `json:"named"`
	Works  []MergeBotStagingPushCancelWorkV2 `json:"works" nullable:"false"`
}

// MergeBotStagingPushCancelWorkV2 is one work the bot stored as lost: the run it was lost from and
// the database time of that store.
type MergeBotStagingPushCancelWorkV2 struct {
	Work       string    `json:"work"`
	Run        int64     `json:"run"`
	ObservedAt time.Time `json:"observed_at"`
}

type MergeBotMainRunV2 struct {
	Commit     string             `json:"commit"`
	IntendedAt time.Time          `json:"intended_at"`
	Build      MergeBotBuildRunV2 `json:"build"`
}

type MergeBotBuildRunV2 struct {
	Jobs   []MergeBotBuildJobV2   `json:"jobs" nullable:"false"`
	Result *MergeBotBuildResultV2 `json:"result"`
}

// MergeBotBuildJobV2 is one Job of a build run. Name is the name the API server gave the Job, empty
// before its create's answer; Run is its run key: its generateName prefix, its RT_RUN and its
// objects' directory.
type MergeBotBuildJobV2 struct {
	Name           string               `json:"name"`
	Run            string               `json:"run"`
	Role           string               `json:"role" enum:"plan,part"`
	Part           int                  `json:"part"`
	Arch           string               `json:"arch"`
	Token          string               `json:"token"`
	ManagerUID     string               `json:"manager_uid"`
	Worker         string               `json:"worker"`
	WorkerUID      string               `json:"worker_uid"`
	End            string               `json:"end" enum:"running,complete,lost"`
	LostReason     string               `json:"lost_reason"`
	Pods           []MergeBotBuildPodV2 `json:"pods" nullable:"false"`
	ManifestDigest string               `json:"manifest_digest"`
	GroupExit      string               `json:"group_exit"`
	Objects        []BuildObjectRef     `json:"objects" nullable:"false"`
}

type MergeBotBuildPodV2 struct {
	Name     string              `json:"name"`
	UID      string              `json:"uid"`
	OwnerUID string              `json:"owner_uid"`
	Phase    string              `json:"phase"`
	Ended    []BuildContainerEnd `json:"ended" nullable:"false"`
	EndedAt  *time.Time          `json:"ended_at"`
}

type MergeBotBuildResultV2 struct {
	Outcome    string                   `json:"outcome" enum:"passed,failed,none"`
	Reason     string                   `json:"reason"`
	RecordedAt time.Time                `json:"recorded_at"`
	BaseRuns   []MergeBotBuildBaseRunV2 `json:"base_runs,omitempty"`
}

type MergeBotBuildBaseRunV2 struct {
	Staging string `json:"staging"`
	Push    int    `json:"push"`
}

type MergeBotRetryPairV2 struct {
	Target string `json:"target"`
	Key    string `json:"key"`
}

type MergeBotStagingCancelV2 struct {
	Work  string `json:"work"`
	Count int    `json:"count"`
}

type MergeBotStagingLeftV2 struct {
	Number  int    `json:"number"`
	Head    string `json:"head"`
	Reason  string `json:"reason" enum:"own_failure,cancelled_three_times,conflict,stale_stack,not_ready,failed_alone,layer_below_left,check_not_proven"`
	Run     int64  `json:"run"`
	Test    string `json:"test"`
	Told    bool   `json:"told"`
	Comment string `json:"comment"`
}

type BaseRun struct {
	Run     int64 `json:"run"`
	Attempt int   `json:"attempt"`
}

// BuildObjectRef is one object of a Job's manifest.
type BuildObjectRef struct {
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
}

// BuildContainerEnd is one container's terminated state.
type BuildContainerEnd struct {
	Name     string `json:"name"`
	ExitCode int    `json:"exit_code"`
	Message  string `json:"message"`
}
