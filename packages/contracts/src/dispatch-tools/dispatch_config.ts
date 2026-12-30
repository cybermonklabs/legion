import { configProblem, type DispatchToolSpec } from "./shared";

export function dispatch_config() {
  return {
    name: "dispatch_config",
    order: 4500,
    example: { action: "get", setting: "legion-daemon", project: "CORE" },
    description:
      "Read or change Dispatch settings. Use dispatch config list, get, set or unset. " +
      "The CLI takes action, setting and value as positional arguments in that order, followed by --project for project settings; it does not take --action, --setting or --value. " +
      "Use architecture-sources/owner/name or spec-sources/owner/name to set or unset one source. " +
      "Every set and unset needs the settings scope. Where the project's daemon runs under dispatch_token_broker " +
      "with controller_p0 on (Dispatch binds a controller for P0 and settings only from that daemon's publication), the project's registered " +
      "Legion controller, on a broker credential that proves its session, sets and unsets its own project's default-assignee, " +
      "proven-sessions, architecture-sources and spec-sources without it, and no other setting, no deployment setting included. " +
      "For either source setting, use an existing branch name, not a commit, HEAD or a refs/ path. On SOURCE_ACCESS, check GitHub App access and the branch name. " +
      "Adding an architecture source imports nothing until the scheduled import or dispatch architecture-sync. Changing its branch keeps existing components until import. " +
      "Removing an architecture source removes its components. Other sources stay. On SOURCE_NOT_FOUND, list the sources to check the repository name. " +
      "Structured values are JSON objects with the setting's fields; server-owned read-only fields may be sent back and are dropped. Any other key, including actor, is refused, since this session is always the writer. " +
      "Delivery JSON replaces the whole record, so read the current value first; omitted optional fields are cleared. " +
      "gated-steps is read-only: the daemon publishes its configured steps at every boot. " +
      "new-issue takes a JSON object with string label and session; unset restores the environment defaults. " +
      "A daemon must prove its session to publish role holders, whether proven-sessions is on or off. " +
      "Enable proven-sessions only after the project's daemon " +
      "and pods use their own tokens: enabling it earlier stops an architect on the shared token " +
      "from filing a child with no priority under a P0 parent, and records results made with that token without a role.",
    arguments: (z) => ({
      action: z.enum(["list", "get", "set", "unset"]).describe("Action to take."),
      setting: z.string().describe("Setting name.").optional(),
      value: z.string().describe("Value to set; structured values are JSON.").optional(),
      project: z.string().describe("Project key for project settings.").optional(),
    }),
    validation: {
      check: (value) => configProblem(value) === undefined,
      message: "Give a supported action, setting and value.",
      refusal: (value) => configProblem(value) ?? "Give a supported action, setting and value.",
    },
    strict: true,
  } as const satisfies DispatchToolSpec;
}
