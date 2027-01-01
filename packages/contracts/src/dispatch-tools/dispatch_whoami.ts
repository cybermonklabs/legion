import type { DispatchToolSpec } from "./shared";

export function dispatch_whoami() {
  return {
    name: "dispatch_whoami",
    order: 5700,
    example: {},
    description:
      "Check which identity and permissions Dispatch sees. " +
      "The command shows the session the credential proves, or the current host session if it proves none. " +
      "It flags a mismatch. Dispatch can refuse a write that names a different session with ACTOR_SESSION_MISMATCH. " +
      "Person-scoped state changes record the person. A read-only credential cannot write. " +
      "\n\nThe owner is the lowercase email of the person you act for. A shared or service-only credential has no owner. " +
      "If you omit the assignee when you create an issue, Dispatch uses the owner. " +
      "With no owner, it uses the same-project parent's assignee, then the project's default. " +
      "An ask uses its explicit recipient, then the issue assignee, then the project default. " +
      "If a machine service credential reports SIGN_IN_REQUIRED on a write, run `agent-secrets login` on that machine. " +
      "\n\nThe project is the project named by the credential, if any. " +
      "A named project does not rule out writes in other public projects. It excludes private projects it does not name. " +
      "A credential scoped to a project cannot make deployment-wide writes such as project creation. " +
      "A token that was held to one project and lost it cannot make them either, and reaches no private project. " +
      "\n\nA job's broker token writes as its service and has no OAuth scopes. " +
      "If a route requires a scope, Dispatch refuses it before checking project access. Use a credential with that scope. " +
      "A public job token or an exchange token with no named project follows the rules for credentials without a project. " +
      "\n\nThe tool returns session, owner, service, project, project_scope and scopes. " +
      "Service is the verified account or broker service, or null. project_scope is the broker scope, or null for other credentials. " +
      "project_lost is true for a token that was held to one project and lost it, and absent for every other. " +
      "scopes lists the credential's OAuth scopes. An empty list means none. Null means Dispatch did not report scopes.",
    arguments: () => ({}),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
