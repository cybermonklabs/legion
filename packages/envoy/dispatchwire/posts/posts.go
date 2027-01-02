// Package posts holds the public JSON shapes of Dispatch's comments and messages.
package posts

// AnchorInput selects document text by quote or identifies a browser-owned mark.
type AnchorInput struct {
	Artifact       string            `json:"artifact" required:"true"`
	Quote          *string           `json:"quote,omitempty"`
	Occurrence     *int              `json:"occurrence,omitempty"`
	MarkID         *string           `json:"mark_id,omitempty"`
	BlockRange     *AnchorBlockRange `json:"block_range,omitempty"`
	SourceSnapshot *string           `json:"source_snapshot,omitempty" description:"Base64-encoded Yjs snapshot of the live source for a project document comment without a mark."`
}

type AnchorBlockRange struct {
	BlockID string `json:"block_id" required:"true"`
	From    int    `json:"from" required:"true" minimum:"0" description:"Start offset in UTF-16 units from the start of the block's editor content."`
	To      int    `json:"to" required:"true" minimum:"1" description:"Exclusive end offset in UTF-16 units from the start of the block's editor content."`
	Quote   string `json:"quote" required:"true"`
}

// CommentCreate is a new comment, without the member actor, which names its writer.
type CommentCreate struct {
	Body         string       `json:"body"`
	Anchor       *AnchorInput `json:"anchor,omitempty" ornull:"true"`
	ReplyTo      *string      `json:"reply_to,omitempty" nullable:"true"`
	ReplyToBlock *string      `json:"reply_to_block,omitempty" nullable:"true"`
	Quote        *string      `json:"quote,omitempty" nullable:"true"`
	Occurrence   *int         `json:"occurrence,omitempty" nullable:"true"`
	AskID        *string      `json:"ask_id,omitempty" nullable:"true"`
	Mentions     []struct {
		Target string `json:"target" required:"true"`
	} `json:"mentions,omitempty" nullable:"true"`
	Delivery   *string `json:"delivery,omitempty" nullable:"true"`
	Turn       *string `json:"turn,omitempty" nullable:"true"`
	Suggestion *struct {
		ReplaceWith string `json:"replace_with"`
	} `json:"suggestion,omitempty" ornull:"true"`
	Visibility string  `json:"visibility,omitempty" enum:"project,author"`
	Note       bool    `json:"note,omitempty" description:"True for an agent's comment that is for everyone on the issue: it stands under All in the issue's Conversation, where an agent's comment that names nobody stands under Agents. It reaches nobody's Inbox. Only a session may send it, on an issue, for a comment that is no reply, has no anchor and names nobody; any other comment with it is refused. The answer repeats note where the comment has it."`
	Under      *string `json:"under,omitempty" nullable:"true" description:"The dispatch:// address of the node of the issue's conversation tree the comment is written under: the issue itself, which writes it at the top of the tree, a requirement or a check of the issue, a rejected one included, or an ask or a comment of the issue, which makes it the reply to that ask or comment."`
	After      *string `json:"after,omitempty" nullable:"true" description:"With under, the dispatch:// address of the node right above the comment's place among the nodes that stand right under under, or under's own address for the first place. The comment stays at that place whatever is written later. A rejected or withdrawn node stays on the page, so after may name it. Without after, the comment stands after every node under under made before it."`
	RespondsTo *string `json:"responds_to,omitempty" nullable:"true" description:"The dispatch:// address of an earlier ask or comment of the issue that stands right under the same node of the issue's conversation tree as this comment, dispatch://KEY/ask/<id> or dispatch://KEY/comment/<id>: the row this comment responds to. Without under the comment is written under that same node, and without after it stands after that row and the rows that respond to it."`
}

// CommentReply answers one delivery of a comment to a party that it names, without the member
// actor, which names its writer.
type CommentReply struct {
	Target       *string `json:"target,omitempty" nullable:"true"`
	Attempt      int     `json:"attempt" required:"true"`
	Body         *string `json:"body,omitempty" nullable:"true"`
	Error        *string `json:"error,omitempty" nullable:"true"`
	ReplyToBlock *string `json:"reply_to_block,omitempty" nullable:"true"`
	Quote        *string `json:"quote,omitempty" nullable:"true"`
	Occurrence   *int    `json:"occurrence,omitempty" nullable:"true"`
}

// MessageReply answers one delivery of a message to an agent, without the member actor, which names
// its writer.
type MessageReply struct {
	Attempt        int     `json:"attempt" required:"true"`
	Body           *string `json:"body,omitempty" nullable:"true"`
	Error          *string `json:"error,omitempty" nullable:"true"`
	CommandOutcome *string `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
	InReplyToBlock *string `json:"in_reply_to_block,omitempty" nullable:"true"`
	Quote          *string `json:"quote,omitempty" nullable:"true"`
	Occurrence     *int    `json:"occurrence,omitempty" nullable:"true"`
}
