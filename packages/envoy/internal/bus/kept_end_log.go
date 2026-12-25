package bus

// KeptCopyEndedLine is the message of the listener's line for a role message, or a hand-over's copy
// of a direct message, that it ended without forwarding it. The line is ERROR, with a KeptCopyUntold kind under KeptCopyUntoldKey, where no
// dead letter or Dispatch expiry notice accounts for the message; the AWS listener's
// kept-copy-unaccounted alarm counts that line where its reason is a size reason.
const KeptCopyEndedLine = "listener ended a kept role message it cannot forward"

// The keys of the ended line's reason and of the kind that says why nobody is told.
const (
	KeptCopyReasonKey = "reason"
	KeptCopyUntoldKey = "kind"
)

// The reasons of a copy that is too large to store: past the server's max payload only with its
// Envoy-Origin-Subject header, or past it without that header.
const (
	KeptCopyReasonOriginTooLarge = "origin_too_large"
	KeptCopyReasonTooLarge       = "too_large"
)

// The kinds of an ended message that nobody is told of: one that names no sender session and that
// Dispatch does not answer for, one that Dispatch answers for and that no kept lane holds, one on
// the role lane whose dead letter was not confirmed within the end's bound, and one at a terminal key
// conflict or too large to store whose dead letter or notice was refused for good.
const (
	KeptCopyUntoldNoSender         = "no_sender"
	KeptCopyUntoldDispatchNoNotice = "dispatch_no_notice"
	KeptCopyUntoldEndUnsent        = "end_unsent"
	KeptCopyUntoldLetterRefused    = "letter_refused"
)
