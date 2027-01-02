// Package agentloop runs model calls and, for multi-step runs, the tools those calls request.
//
// CallRequest.Compact sends an OpenAI Responses compaction trigger or requests an on-demand
// summary from Anthropic Messages. The request keeps the tools and model effort but does not
// require a tool call or a structured reply. The returned CompactionBlock is not sent to OnText.
// OpenAI returns an item ID and encrypted content; Anthropic returns summary text and the native
// block, including its signed fields. Replay the block only to the same API kind and requested
// model. Chat Completions does not send compaction blocks.
// An Anthropic request prefix retains the restored blocks, not the SDK's placeholders.
package agentloop
