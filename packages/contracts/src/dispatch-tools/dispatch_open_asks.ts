import { asOfArgument, type DispatchToolSpec } from "./shared";

export function dispatch_open_asks() {
  return {
    name: "dispatch_open_asks",
    order: 5500,
    example: {},
    description:
      "List open asks by whose turn it is. Each group lists the higher priority level first, then older asks first. " +
      "Check this list before reporting that you need a person's reply. " +
      "Without --project, it lists only your own asks.",
    arguments: (z) => ({
      project: z
        .string()
        .describe(
          "List all open asks on this project's issues and documents, regardless of author."
        )
        .optional(),
      as_of: asOfArgument(
        z,
        "List the asks open at that time and measure their age from that time."
      ),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
