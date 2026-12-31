import type { DispatchToolSpec } from "./shared";

export function dispatch_resolve_ask() {
  return {
    name: "dispatch_resolve_ask",
    order: 800,
    example: {
      ask: "01234567-0000-4000-8000-000000000001",
      kind: "retracted",
      reason: "A newer question supersedes this one.",
    },
    description:
      "Close an open ask without recording a person's answer. Dispatch also closes its ask block, if any. " +
      "A session with write access may close another session's ordinary ask by its full ID. " +
      "Only the author or the person may close an approval request. " +
      "To close an approval request as the person, use a person-scope credential that is not a pod credential. " +
      "Resolve an issue's ask only while the issue is open. Closing the issue withdraws its open asks. " +
      "After reopening the issue, check that the ask reopened before resolving it.",
    arguments: (z) => ({
      ask: z
        .string()
        .describe(
          "Full ask ID or dispatch:// ask link. An 8+ hex prefix must identify one of your open asks."
        ),
      kind: z
        .enum(["retracted", "resolved"])
        .describe(
          "Use retracted when the question no longer applies. Use resolved when you found the answer."
        ),
      reason: z
        .string({ min: 1 })
        .describe(
          'Say why no reply is needed. Dispatch reserves the prefix "removed from the document in version".'
        ),
    }),
  } as const satisfies DispatchToolSpec;
}
