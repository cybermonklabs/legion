import type { DispatchToolSpec } from "./shared";

export const dispatch_resolve_ask = {
  name: "dispatch_resolve_ask",
  order: 800,
  example: {
    ask: "01234567-0000-4000-8000-000000000001",
    kind: "retracted",
    reason: "A newer question supersedes this one.",
  },
  description:
    "Retract an open question that is moot or resolve one after finding the answer. This closes " +
    "the question without answering it. An ask that lives as an `ask` block in a document is " +
    'closed in the document too. A reason beginning "removed from the document in version" is ' +
    "refused: that marks a retraction the document's own settlement wrote. Use retracted for an ask " +
    "a newer one replaces or the design made moot, resolved for one whose answer you found; an " +
    "answered ask cannot be resolved, and resolving records no decision by a person. An approval " +
    "request is closed only by the session that asked for it or by a credential holding the person " +
    "scope; any other session is refused (403 NOT_AUTHOR). An issue's " +
    "close withdrew its open asks (kind withdrawn, which only Dispatch writes, never this tool); " +
    "a person who chose not to answer declined the ask on a route of their own (kind declined, " +
    "which only they write, never this tool); " +
    "an ask on a closed issue is refused (409 ISSUE_CLOSED): reopen the issue first.",
  arguments: (z) => ({
    ask: z
      .string()
      .describe(
        "Ask id (uuid) to close; an 8+ hex prefix unique among this session's own open asks " +
          "works too."
      ),
    kind: z
      .enum(["retracted", "resolved"])
      .describe("Whether the ask is retracted or self-resolved."),
    reason: z.string({ min: 1 }).describe("Why the open ask no longer needs a human answer."),
  }),
} as const satisfies DispatchToolSpec;
