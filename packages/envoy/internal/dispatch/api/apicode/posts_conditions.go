package apicode

var (
	CommentMissing = Condition{"comment missing"}
	MessageMissing = Condition{"message missing"}
)

var (
	BroadcastMissing = Condition{"broadcast missing"}
)

var (
	DeliveryMissing = Condition{"delivery missing"}
)

var (
	// CommentInAskThread is a comment of an ask's thread on a route of a comment thread's
	// followers, which an ask's thread has none of: the ask's are its own.
	CommentInAskThread = Condition{"comment in an ask's thread"}
	// ThreadWithoutRoot is a comment whose thread reaches no root comment within the replies a
	// walk up the thread reads (recipients.MaxDepth), on a route of a comment thread's
	// followers, which name a thread by its root.
	ThreadWithoutRoot = Condition{"comment thread without a root"}
)

var (
	// PostWithdrawn is a write that would put text on a post its author deleted, or under it.
	PostWithdrawn = Condition{"post deleted"}
)

var (
	// BodyHoldsDecisionBlock is a post's body that holds a decision block.
	BodyHoldsDecisionBlock = Condition{"decision block in a body"}
	NoticeRefusalMalformed = Condition{"notice artifact refusal metadata is malformed"}
	NoticeRenderingFailed  = Condition{"notice rendered source still holds a delivering party or decision block"}
	// CommentInvalid is a comment's body or thread members the write refuses: no body, a reply
	// that carries an anchor or a suggestion, a reply_to or an ask_id naming nothing of the owner,
	// a turn that is neither human nor agent, a quote or an occurrence of its reply_to_block's words
	// given outside their form (replyQuoteRefusal).
	CommentInvalid = Condition{"comment input invalid"}
	// MentionInvalid is a comment's mentions, a delivery mode, or a mention target the write
	// refuses, or a mention reply's blank body.
	MentionInvalid = Condition{"mentions invalid"}
	// AskIDShort is a comment's ask_id that is no full ask id.
	AskIDShort = Condition{"ask id not a full id"}
)

var (
	// TurnWithoutAsk is a comment's turn on a comment that answers no ask.
	TurnWithoutAsk = Condition{"turn without an ask"}
)

var (
	// SuggestionActionInvalid is an accept of an unanchored suggestion, or an accept or a reject of
	// a comment that holds no suggestion.
	SuggestionActionInvalid = Condition{"suggestion action invalid"}
	// MessageInvalid is a message's body given blank, an in_reply_to_block the write refuses, or a
	// quote or an occurrence of that block's words given outside their form (replyQuoteRefusal).
	MessageInvalid = Condition{"message input invalid"}
	// MessageInputRefused is a message's target, delivery mode or in_reply_to the write refuses,
	// or a delivery reply's blank body.
	MessageInputRefused = Condition{"message target or delivery refused"}
	// BroadcastInputInvalid is a broadcast's delivery mode or sessions the write refuses.
	BroadcastInputInvalid = Condition{"broadcast input invalid"}
)

var (
	// ReplyNotTheRecipient is a delivery reply from a cookie caller, from a session the attempt is
	// not for, or naming neither or both of body and error.
	ReplyNotTheRecipient = Condition{"reply from a caller that may not answer the attempt"}
	// RoleHolderFollowed is a delivery reply for a role from a session that held the role, after another
	// session has held it and acted for it.
	RoleHolderFollowed = Condition{"reply from a session that another holder of the role has followed"}
	// AcceptNotTheRecipient is a delivery accept from a cookie caller or from a session the attempt
	// is not for.
	AcceptNotTheRecipient = Condition{"accept from a caller that may not take the attempt"}
)

var (
	NoticeCallerNotDaemon = Condition{"notice caller is not the proven project daemon"}
)

var (
	// DirectThreadWithoutSession is a direct conversation read by a credential without the person
	// scope that names no session.
	DirectThreadWithoutSession = Condition{"direct conversation read with no session named"}
	// DirectThreadOfAnotherSession is a direct conversation read as a session it is not addressed
	// to and that has not replied in it.
	DirectThreadOfAnotherSession = Condition{"direct conversation read as a session outside it"}
)

// The conditions of the delivery attempt an accept names (PUT
// /api/v2/messages/{id}/deliveries/{attempt}/state).
var (
	AcceptOfIndirectMessage      = Condition{"accept of a message not sent directly to the session"}
	AcceptOfMessageNoPersonWrote = Condition{"accept of a message no person wrote"}
	AcceptOfAgentWrittenMessage  = Condition{"accept of a message an agent wrote for its person"}
	AcceptOfOtherMode            = Condition{"accept of a message sent neither as a Send nor as an Aside"}
	AcceptOfOlderAttempt         = Condition{"accept of an attempt that is not the message's latest"}
	AcceptAfterAccept            = Condition{"accept of a message accepted before"}
	AcceptOfAttemptNoPersonAsked = Condition{"accept of an attempt no person requested"}
	AcceptOfAttemptAnotherAsked  = Condition{"accept of an attempt another than the author requested"}
	AcceptOfFailedAttempt        = Condition{"accept of a failed attempt"}
	AcceptOfStaleAttempt         = Condition{"accept of an attempt older than a minute"}
)

var (
	// RouteMoved is a comment whose issue's delivery route changed while it was being written.
	RouteMoved = Condition{"delivery route changed"}
	// DeleteRacedSend is a delete of a post whose pending send its own sender moved while the
	// delete was being written.
	DeleteRacedSend = Condition{"send moved under a delete"}
	// SuggestionDecided is an accept, a reject or a resolve of a suggestion another caller already
	// accepted or rejected.
	SuggestionDecided = Condition{"suggestion already decided"}
)

var (
	// CommentBodyMoved is a PUT of a comment's body whose If-Match names no ETag of the body the
	// comment holds now: another save, or an index of its blocks, changed it after the editor read it.
	CommentBodyMoved = Condition{"comment body moved"}
)

var (
	// CorrectionOfDirectMessage is an edit or a delete of a message of a conversation with no issue.
	CorrectionOfDirectMessage = Condition{"correction of a direct message"}
	// BroadcastReachesNobody is a broadcast none of whose sessions can take it.
	BroadcastReachesNobody = Condition{"broadcast reaches no session"}
)

var (
	// SuggestionMarkGone is an accept or a reject of a suggestion whose mark is no longer in its
	// document.
	SuggestionMarkGone = Condition{"suggestion mark gone"}
)

var (
	// AcceptRefused is an accept of a suggestion whose replacement the document cannot hold where
	// the suggestion stands.
	AcceptRefused = Condition{"accept refused"}
)

var (
	// RecoveryOfALaterBuild is a repeat of a keyed message write or broadcast whose recovery point
	// names a post a later build wrote with no message side.
	RecoveryOfALaterBuild = Condition{"recovery point of a later build"}
	// PostOfALaterBuild is a session's take or answer of a direct post that a later build wrote as
	// a comment with no issue and no document, which this build holds as no message.
	PostOfALaterBuild = Condition{"direct post of a later build"}
)
