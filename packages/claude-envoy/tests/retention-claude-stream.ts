export type Block =
  | { readonly type: "text"; readonly text: string }
  | {
      readonly type: "tool_use"
      readonly name: string
      readonly input: Record<string, unknown>
    }

export function messageStream(blocks: readonly Block[], id: string): string {
  const events: Record<string, unknown>[] = [
    {
      type: "message_start",
      message: {
        id,
        type: "message",
        role: "assistant",
        model: "standin-model",
        content: [],
        stop_reason: null,
        stop_sequence: null,
        usage: { input_tokens: 5, output_tokens: 1 },
      },
    },
  ]
  blocks.forEach((block, index) => {
    if (block.type === "text") {
      events.push(
        { type: "content_block_start", index, content_block: { type: "text", text: "" } },
        { type: "content_block_delta", index, delta: { type: "text_delta", text: block.text } },
      )
    } else {
      const toolUse = { type: "tool_use", id: `toolu_${id}_${index}`, name: block.name, input: {} }
      events.push(
        { type: "content_block_start", index, content_block: toolUse },
        {
          type: "content_block_delta",
          index,
          delta: { type: "input_json_delta", partial_json: JSON.stringify(block.input) },
        },
      )
    }
    events.push({ type: "content_block_stop", index })
  })
  const stopReason = blocks.some((b) => b.type === "tool_use") ? "tool_use" : "end_turn"
  events.push(
    {
      type: "message_delta",
      delta: { stop_reason: stopReason, stop_sequence: null },
      usage: { output_tokens: 1 },
    },
    { type: "message_stop" },
  )
  return events.map((e) => `event: ${String(e["type"])}\ndata: ${JSON.stringify(e)}\n\n`).join("")
}
