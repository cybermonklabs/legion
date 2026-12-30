package mailrules

// ReportReason contains only fields defined for its code.
type ReportReason struct {
	Code       string
	Since      *int64
	By         string
	Change     *uint64
	Seq        *uint64
	LogSeq     *uint64
	LagMS      *int64
	LogBehind  *uint64
	Session    string
	Why        string
	DirectMail *bool
}

// ReportFacts keeps unread inputs distinct from negative facts.
// LogID is the present log; SessionLogID is the identity in the session's behind mark.
type ReportFacts struct {
	Now                  int64
	LogID                string
	PresenceKnown        bool
	MarkKnown            bool
	LastHeartbeat        int64
	Stopped              bool
	Suspended            bool
	SuspendedSince       int64
	ListKnown            bool
	ListKind             string
	ListBeforeMove       bool
	HandoverTo           string
	HandoverSince        int64
	ListWriting          bool
	Renewal              bool
	ListWritingSince     int64
	ListLost             bool
	LogBehind            uint64
	MoveKnown            bool
	OnOldPath            bool
	Moving               bool
	MoveUnknown          bool
	Move                 uint64
	MoveSince            int64
	FanoutKnown          bool
	FanoutPassed         uint64
	LogLast              uint64
	FanoutWrittenAt      int64
	FanoutStopped        bool
	FanoutWhy            string
	FanoutLagMS          int64
	SessionBehindKnown   bool
	SessionBehind        bool
	SessionLogID         string
	SessionFrom          uint64
	SessionLagMS         int64
	SessionSince         int64
	NewestKnown          bool
	NewestNotThere       bool
	NewestSeq            uint64
	NextKnown            bool
	NextSeq              uint64
	RightUnread          bool
	CopyUnread           bool
	CopyUnreadSince      int64
	CopyTooYoung         bool
	OldMail              bool
	ReaderKnown          bool
	ReaderRunning        bool
	ConsumerPresent      bool
	WaitingKnown         bool
	Waiting              int
	EveryProgramHasAll   bool
	AllWaitingHidden     bool
	ProgramsKnown        bool
	ProgramRunning       bool
	MailProgramRunning   bool
	ConnectionKnown      bool
	NoConnectionEnd      bool
	PlaceKnown           bool
	PlaceWrong           bool
	WrongPlaceSession    string
	BuildKnown           bool
	BuildRefused         bool
	SettingsKnown        bool
	StoreSettings        bool
	OwnMailWaits         bool
	OwnMailWaitsFor      string
	OwnMailWaitsSince    int64
	ListUnchecked        bool
	WholeListWanted      bool
	WholeListWantedSince int64
	NoRow                bool
	GapNotWritten        bool
	NewerRecord          bool
	NewerRecordSession   string
	LookOpen             bool
	LookSession          string
	LookSince            int64
}

// ReportReasons returns every reason supported by known facts, including an empty list.
func ReportReasons(f ReportFacts) []ReportReason {
	out := make([]ReportReason, 0)
	add := func(code string) { out = append(out, ReportReason{Code: code}) }
	if f.PresenceKnown && f.MarkKnown && !f.Suspended && f.Now-f.LastHeartbeat >= 300000 {
		r := ReportReason{Code: "away"}
		if !f.Stopped && f.Now-f.LastHeartbeat <= 3600000 {
			v := f.LastHeartbeat
			r.Since = &v
		}
		out = append(out, r)
	}
	if f.MarkKnown && f.Suspended {
		v := f.SuspendedSince
		out = append(out, ReportReason{Code: "suspended", Since: &v})
	}
	if f.ListKnown && f.ListKind == "handover" {
		v := f.HandoverSince
		out = append(out, ReportReason{Code: "replaced", Since: &v, By: f.HandoverTo})
	}
	if f.MoveKnown && f.OnOldPath {
		v := f.Move
		out = append(out, ReportReason{Code: "old_path", Change: &v})
	}
	if f.MoveKnown && f.Moving {
		v, c := f.MoveSince, f.Move
		out = append(out, ReportReason{Code: "moving", Since: &v, Change: &c})
	}
	if f.MoveKnown && f.MoveUnknown {
		add("move_unknown")
	}
	var entry *ListEntry
	if f.ListKind != "" {
		entry = &ListEntry{Kind: f.ListKind, BeforeMove: f.ListBeforeMove}
	}
	if f.ListKnown && !listCounts(entry) && f.ListKind != "handover" && !f.OnOldPath && !f.Moving && !f.ListWriting {
		direct := f.ListKind == "session_end"
		out = append(out, ReportReason{Code: "no_list", DirectMail: &direct})
	}
	if f.ListKnown && f.ListWriting && !f.Renewal {
		since := f.ListWritingSince
		reason := ReportReason{Code: "list_writing", Since: &since}
		if f.ListLost {
			behind := f.LogBehind
			reason.LogBehind = &behind
		}
		out = append(out, reason)
	}
	if f.FanoutKnown && (f.FanoutStopped || (f.LogLast > f.FanoutPassed && f.Now-f.FanoutWrittenAt >= 60000)) {
		v := f.FanoutWrittenAt
		out = append(out, ReportReason{Code: "fanout_still", Since: &v, Why: f.FanoutWhy})
	}
	if f.FanoutKnown && f.FanoutLagMS > 60000 {
		add("fanout_behind")
	}
	if f.SessionBehindKnown && f.SessionBehind {
		since := f.SessionSince
		reason := ReportReason{Code: "session_behind", Since: &since}
		if f.LogID != "" && f.SessionLogID == f.LogID {
			v, lag := f.SessionFrom, f.SessionLagMS
			reason.LogSeq, reason.LagMS = &v, &lag
		}
		out = append(out, reason)
	}
	if f.NewestKnown && f.NewestNotThere {
		v := f.NewestSeq
		out = append(out, ReportReason{Code: "newest_not_there", Seq: &v})
	}
	if f.NextKnown && f.RightUnread {
		v := f.NextSeq
		out = append(out, ReportReason{Code: "right_unread", Seq: &v})
	}
	if f.NextKnown && f.CopyUnread && f.Now-f.CopyUnreadSince < 600000 {
		v, since := f.NextSeq, f.CopyUnreadSince
		out = append(out, ReportReason{Code: "copy_unread", Seq: &v, Since: &since})
	}
	if f.NextKnown && f.CopyTooYoung {
		v := f.NextSeq
		out = append(out, ReportReason{Code: "copy_too_young", Seq: &v})
	}
	if f.WaitingKnown && f.Waiting > 0 && f.AllWaitingHidden {
		add("hidden_by_rights")
	}
	if f.ProgramsKnown && f.ProgramRunning && !f.MailProgramRunning {
		add("no_mail_program")
	}
	if f.ConnectionKnown && f.NoConnectionEnd {
		add("no_connection_end")
	}
	if f.NextKnown && f.OldMail {
		v := f.NextSeq
		out = append(out, ReportReason{Code: "old_mail", Seq: &v})
		if f.ReaderKnown && (!f.ReaderRunning || !f.ConsumerPresent) {
			out = append(out, ReportReason{Code: "reader_silent", Seq: &v})
		}
	}
	if f.WaitingKnown && f.Waiting > 0 && f.EveryProgramHasAll {
		add("host_busy")
	}
	if f.OwnMailWaits {
		since := f.OwnMailWaitsSince
		out = append(out, ReportReason{Code: "own_mail_waits", Session: f.OwnMailWaitsFor, Since: &since})
	}
	if f.ListUnchecked {
		add("list_unchecked")
	}
	if f.WholeListWanted {
		since := f.WholeListWantedSince
		out = append(out, ReportReason{Code: "whole_list_wanted", Since: &since})
	}
	if f.NoRow {
		add("no_row")
	}
	if f.GapNotWritten {
		add("gap_not_written")
	}
	if f.NewerRecord {
		out = append(out, ReportReason{Code: "newer_record", Session: f.NewerRecordSession})
	}
	if f.LookOpen {
		since := f.LookSince
		out = append(out, ReportReason{Code: "look_open", Session: f.LookSession, Since: &since})
	}
	if f.PlaceKnown && f.PlaceWrong {
		out = append(out, ReportReason{Code: "place_wrong", Session: f.WrongPlaceSession})
	}
	if f.BuildKnown && f.BuildRefused {
		add("build_refused")
	}
	if f.SettingsKnown && f.StoreSettings {
		add("store_settings")
	}
	return out
}

// LogMayHoldMore distinguishes an empty mailbox from fan-out work not yet copied.
func LogMayHoldMore(reasons []ReportReason) bool {
	for _, reason := range reasons {
		switch reason.Code {
		case "no_list", "session_behind", "fanout_still", "fanout_behind":
			return true
		}
	}
	return false
}
