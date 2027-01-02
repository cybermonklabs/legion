package apicode

var (
	AskMissing    = shared("ask missing", AskNotFound)
	AnswerMissing = shared("answer missing", AnswerNotFound)
)

var (
	// AskKindRefused is an ask's kind that is not question.
	AskKindRefused = Condition{"ask kind refused"}
	// AskInvalid is an ask's question, options or urgency the write refuses.
	AskInvalid = Condition{"ask input invalid"}
	// ComparisonStopped is the comparison of a question that the server's own stop ended.
	ComparisonStopped = Condition{"ask comparison stopped by the server's shutdown"}
	// UnderNamesNoNode is an ask's or a comment's under that names no node of its issue's
	// conversation tree the writer may write under, and a comment's under that names a message.
	UnderNamesNoNode = Condition{"under names no node"}
	// AfterNamesNoSibling is an after that names neither the node the write's under names nor a
	// node that stands right under it that the writer can read.
	AfterNamesNoSibling = Condition{"after names no node under under"}
	// RespondsToNamesNoSibling is an ask's or a comment's responds_to that names no comment or ask of
	// its issue the writer can read, or one that stands under another node than the write's under.
	RespondsToNamesNoSibling = Condition{"responds_to names no sibling"}
)

var (
	// SnoozeInvalid is an ask mark's snoozed_until left out or not in the future.
	SnoozeInvalid = Condition{"snooze invalid"}
)

var (
	// QuestionSourceWithoutDocument is an ask list's source (a document, an ask, a comment or a
	// message) whose text belongs to no document that the caller may see.
	QuestionSourceWithoutDocument = Condition{"question source on no document"}
)

var (
	// SessionNotFollowing is the unfollow of an ask by a session that does not follow it.
	SessionNotFollowing = Condition{"session not following"}
)

var (
	// AskBlockMissing is an answer, a resolution, a decline or a reword of a block ask whose block
	// its document no longer holds, which settlement has not retracted the ask for yet.
	AskBlockMissing = Condition{"ask block missing"}
)

var (
	// AskBlockRefused is an ask block a write puts into a document that does not read as an ask,
	// or a write that changes or drops the block of an open ask.
	AskBlockRefused = Condition{"ask block refused"}
)

var (
	// AskBlockUnrepresentable is a reword of an ask that its block in the document cannot carry as
	// written.
	AskBlockUnrepresentable = Condition{"ask block unrepresentable"}
)

// The conditions of an ask's write: its reword, its answer, its decline and resolution, its
// followers.
var (
	AskNotOpenToEdit = Condition{"reword of an ask that is not open"}
	AskKindChange    = Condition{"reword of an approval ask"}
	// AskAnsweredBefore is a resolve or a decline of an ask already answered.
	AskAnsweredBefore = Condition{"ask answered before"}
	// AnsweredFirstByAnother is a first answer to an ask somebody answered first.
	AnsweredFirstByAnother  = Condition{"ask answered first by another"}
	AskResolvedBefore       = Condition{"ask resolved before"}
	AnswerMoved             = Condition{"answer changed since it was read"}
	ApprovalAnsweredBefore  = Condition{"answer change of an approval"}
	QuestionEditedSinceRead = Condition{"question edited since it was read"}
	ApprovalDeclined        = Condition{"decline of an approval request"}
	AnswerInvalid           = Condition{"answer invalid"}
	ResolutionInvalid       = Condition{"resolution invalid"}
	NotTheAnswerer          = Condition{"answer change by another than the answerer"}
	// AskWaitsOnAnother is a decision on an ask that does not wait on the person whom the decision names.
	AskWaitsOnAnother = Condition{"ask waits on another than the decision names"}
	// ApproveOnlyTokenDecidesElse is a decision under an approve-only token that is no approval and asks for no changes.
	ApproveOnlyTokenDecidesElse = Condition{"approve-only token decides else than by a review"}
	// DecidedRequestMoved is a decision on documents whose open approval request it does not name, or that names other
	// documents than that request.
	DecidedRequestMoved     = Condition{"approval request of a decision moved"}
	FollowerSessionBlank    = Condition{"follower session blank"}
	FollowerSessionNotToken = Condition{"trimmed follower session ID is not one literal notification address token"}
	FollowerSessionTooLong  = Condition{"new follower's session ID over the longest one the server stores"}
	FollowerUnreached       = Condition{"new follower that what its limited writer says does not reach"}
	FollowOfAnotherSession  = Condition{"follow of another session without the person scope"}
)

var (
	// ExcludeIssueInvalid is an issue a related search excludes that is no issue key of the
	// project, or a list of them longer than the bound.
	ExcludeIssueInvalid = Condition{"excluded issue invalid"}
)

var (
	// RewriteModelUnconfigured and DefineModelUnconfigured are a person's Rewrite and Define on a
	// Dispatch that sets no model group for them (DISPATCH_REWRITE_DEFINE_MODEL_* unset): one
	// condition for each route, since a Rewrite answers it RewriteNoModel and a Define DefineNoModel.
	RewriteModelUnconfigured = Condition{"model group of Rewrite unconfigured"}
)

// The conditions of a person's Rewrite.
var (
	// RewriteInstructionsOverBound is a Rewrite whose instructions hold more characters than their
	// bound, counted as code points once the white space at both ends is trimmed.
	RewriteInstructionsOverBound = Condition{"rewrite instructions over their bound"}
	// RewriteBodyGiven is a Rewrite with no instructions, POST /asks/{id}/rewrites, sent a body that
	// holds anything: the route takes none.
	RewriteBodyGiven = Condition{"rewrite body given"}
)
