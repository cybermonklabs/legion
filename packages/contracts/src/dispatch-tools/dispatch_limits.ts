import type { DispatchToolSpec } from "./shared";

export const dispatch_limits = {
  name: "dispatch_limits",
  order: 5800,
  example: {},
  description:
    "Print the server's limits for write bodies, ask wording and options, requests, documents, and handoffs. " +
    "The server refuses a write that exceeds a limit and names the field or block. " +
    "For the separate command-line question limit, run dispatch ask --help.",
  arguments: () => ({}),
  strict: true,
} as const satisfies DispatchToolSpec;
