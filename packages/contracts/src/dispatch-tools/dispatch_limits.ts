import type { DispatchToolSpec } from "./shared";

export function dispatch_limits() {
  return {
    name: "dispatch_limits",
    order: 5800,
    example: {},
    description:
      "Read the server's limits for write bodies, the question and options of an ask, event bodies, requests, documents and handoffs. " +
      "The server refuses writes that exceed the write limits. The event-body limit cuts only the event copy. " +
      "Read the original comment or message for the full body. For the separate command-line question limit, run dispatch ask --help.",
    arguments: () => ({}),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
