export const wordsOf = (name: string): string => `the words of ${name}`

export const agentMailTo = (topic: string, name: string, fields: object = {}): string =>
  JSON.stringify({
    source: "agent",
    source_session: "sender",
    source_event_id: name,
    event_id: name,
    dedupe_key: name,
    trace_id: name,
    topic,
    issued_at: Date.now(),
    payload_summary: wordsOf(name),
    ...fields,
  })
