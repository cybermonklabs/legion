import { PROJECT_NAME_MAX } from "../dispatch-api-constants";
import { type DispatchToolSpec, PROJECT_KEY_RULE } from "./shared";

export const dispatch_project = {
  name: "dispatch_project",
  order: 4900,
  example: { key: "CORE", name: "Core" },
  description:
    "Create a Dispatch project from a key and a name, so issues and project documents can be filed under it. " +
    "Projects cannot be renamed or deleted, so a mistyped key stays for good: check the keys that exist first " +
    "with dispatch projects. When a person asks for a project, make the key from its name. Check the key with " +
    "dispatch projects. If the key is free, create the project. Ask the person only when the key is in use. " +
    "A key that already exists is refused " +
    "with 409 PROJECT_EXISTS whoever created it, so after a retry it can mean the first call made the project. " +
    `A key that is not a project key (${PROJECT_KEY_RULE}) or an empty name is refused with 400 ` +
    `INVALID_PROJECT, and a name over ${PROJECT_NAME_MAX} characters with 400 CAP_EXCEEDED. ` +
    "Every project names a default assignee, the person its unowned work lands on: the login " +
    "default_assignee names, else the person creating the project, else the person your " +
    "credential acts for. A call that names none under a credential acting for no person is " +
    "refused with 400 INVALID_PROJECT naming default_assignee, so ask a person who it should " +
    "be rather than choosing one. A login nobody has signed in with is refused with 400 " +
    "ASSIGNEE_NOT_ALLOWED. The answer names the default the project took. When no person " +
    "asked for a project and an existing project already covers the work, do not create a project. File an " +
    "issue in that project with dispatch issue.",
  arguments: (z) => ({
    key: z.string().describe("The new project's key, such as CORE."),
    name: z
      .string({ max: PROJECT_NAME_MAX })
      .describe(
        `The project's name, shown beside its key, at most ${PROJECT_NAME_MAX} characters.`
      ),
    default_assignee: z
      .string()
      .describe(
        "Email of the project's default assignee. An issue created with no assignee named can fall back to them; so does a question without an explicit recipient on an unassigned issue. They must have signed in to Dispatch. Left out, this falls to the person creating the project, else the person your credential acts for; a credential that acts for nobody must name it."
      )
      .optional(),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
