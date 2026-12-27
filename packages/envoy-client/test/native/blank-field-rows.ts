/**
 * Envelopes with a text field that is blank, or only seems so, and whether `readEnvelope` takes each.
 * Each row is BLANK_FIELD_BASE, a one-line message with neither payload nor payload_ref, with the
 * fields of `set` written over it. White space is what Go's unicode.IsSpace reports: U+0085 is white
 * space there, which JavaScript's trim keeps, and U+FEFF is not, which trim removes.
 */
export const BLANK_FIELD_BASE: Readonly<Record<string, unknown>> = {
  event_id: "evt-blank-fields",
  source: "agent",
  source_event_id: "agent.ses_sender.evt-blank-fields",
  source_session: "ses_sender",
  topic: "notifications.agent.ses_blank_fields",
  dedupe_key: "agent.ses_blank_fields.0123456789abcdef0123456789abcdef",
  issued_at: 1794992400000,
  payload_summary: "A one-line message",
  trace_id: "trace-blank-fields",
  sender: { session_id: "ses_sender" },
};

export interface BlankFieldRow {
  readonly name: string;
  readonly set: Readonly<Record<string, unknown>>;
  readonly valid: boolean;
}

export const BLANK_FIELD_ROWS: readonly BlankFieldRow[] = [
  { name: "a one-line message, with neither payload nor payload_ref", set: {}, valid: true },
  {
    name: "a payload_summary with words inside white space",
    set: { payload_summary: " \t A one-line message \n" },
    valid: true,
  },
  {
    name: "a payload_summary of a byte-order mark (U+FEFF) alone, which Go does not take for white space",
    set: { payload_summary: "\ufeff" },
    valid: true,
  },
  { name: "an empty payload_summary", set: { payload_summary: "" }, valid: false },
  { name: "a payload_summary of spaces", set: { payload_summary: "   " }, valid: false },
  {
    name: "a payload_summary of tabs and newlines",
    set: { payload_summary: "\t\n\t\r\n" },
    valid: false,
  },
  {
    name: "a payload_summary of a next line (U+0085) alone",
    set: { payload_summary: "\u0085" },
    valid: false,
  },
  {
    name: "a payload_summary of an ideographic space (U+3000) alone",
    set: { payload_summary: "\u3000" },
    valid: false,
  },
  {
    name: "a payload_summary of spaces beside a payload",
    set: { payload_summary: "   ", payload: "The whole message." },
    valid: false,
  },
  { name: "an event_id of spaces", set: { event_id: "   " }, valid: false },
  { name: "a source_event_id of spaces", set: { source_event_id: "   " }, valid: false },
  { name: "a topic of spaces", set: { topic: "   " }, valid: false },
  { name: "a dedupe_key of spaces", set: { dedupe_key: "   " }, valid: false },
  { name: "a trace_id of spaces", set: { trace_id: "   " }, valid: false },
  { name: "a role of spaces", set: { role: "   " }, valid: false },
  { name: "an in_reply_to of spaces", set: { in_reply_to: "   " }, valid: false },
  { name: "a supersedes of spaces", set: { supersedes: "   " }, valid: false },
  { name: "a sender.session_id of spaces", set: { sender: { session_id: "   " } }, valid: false },
];
