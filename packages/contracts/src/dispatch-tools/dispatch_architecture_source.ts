import type { DispatchToolSpec } from "./shared";

export function dispatch_architecture_source() {
  return {
    name: "dispatch_architecture_source",
    order: 5300,
    example: { action: "list", project: "CORE" },
    description:
      "List repositories whose .dispatch/architecture/ files define project components. Each repository has one source. " +
      "The list gives each owner/repo@branch, its last imported commit, component count and last error. " +
      "Use dispatch config set or unset architecture-sources/<owner>/<repo> to change sources.",
    arguments: (z) => ({
      action: z.enum(["list"]).describe("list the sources."),
      project: z.string().describe("Project key whose architecture sources to list, such as CORE."),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
