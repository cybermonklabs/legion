import type { DispatchToolSpec } from "./shared";

export const dispatch_spec_source = {
  name: "dispatch_spec_source",
  order: 5400,
  example: { action: "list", project: "CORE" },
  description:
    "List the repositories whose approved spec a project holds. Use dispatch config set or " +
    "unset spec-sources/<owner>/<repo> to change sources.",
  arguments: (z) => ({
    action: z.enum(["list"]).describe("list the sources."),
    project: z.string().describe("Project key whose spec sources to list, such as CORE."),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
