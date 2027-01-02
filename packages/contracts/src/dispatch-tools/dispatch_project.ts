import { PROJECT_NAME_MAX } from "../dispatch-api-constants";
import { type DispatchToolSpec, PROJECT_KEY_RULE } from "./shared";

export function dispatch_project() {
  return {
    name: "dispatch_project",
    order: 4900,
    example: { key: "CORE", name: "Core" },
    description:
      "Create a project only when a person requests one. On PROJECT_SCOPE_DEPLOYMENT, use a credential that can write deployment settings. " +
      "Use dispatch issue for work that belongs in an existing project. " +
      "Derive the key from the name and check dispatch projects before creating it. No route renames it, and only a person can delete it, in Settings. A deleted project keeps its key. " +
      "If that key is already in use, ask the person for another. On PROJECT_EXISTS after a retry, check whether the first call created it. " +
      "The result names the saved default assignee.",
    arguments: (z) => ({
      key: z.string().describe(`Project key: ${PROJECT_KEY_RULE}.`),
      name: z
        .string({ max: PROJECT_NAME_MAX })
        .describe(`Project name with visible text, at most ${PROJECT_NAME_MAX} UTF-16 units.`),
      default_assignee: z
        .string()
        .describe(
          "Email of the default assignee, who must have signed in to Dispatch. Unassigned issues and asks can fall back to this person. " +
            "If omitted, Dispatch uses the person creating the project or the person your credential acts for. " +
            "If your credential acts for nobody, ask who should be the default assignee and pass their email."
        )
        .optional(),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
