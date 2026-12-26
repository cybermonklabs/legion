import type { DispatchToolSpec } from "./shared";

export const dispatch_architecture_source = {
  name: "dispatch_architecture_source",
  order: 5300,
  example: { action: "list", project: "CORE" },
  description:
    "List a project's architecture sources, repositories whose .dispatch/architecture/ files " +
    "make its component model. Each line names the branch, last imported commit, component " +
    "count and last error. Use dispatch config set or unset architecture-sources/<owner>/<repo> " +
    "to change sources.",
  arguments: (z) => ({
    action: z.enum(["list"]).describe("list the sources."),
    project: z.string().describe("Project key whose architecture sources to list, such as CORE."),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
