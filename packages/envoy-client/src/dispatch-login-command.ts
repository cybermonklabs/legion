/**
 * The surface of `dispatch login --device`, a command of the `dispatch` command line that no
 * Dispatch tool spec defines: its name, the sentence `dispatch --help` lists and its help. The
 * command itself is `dispatch-commands/login.ts`.
 *
 * This module imports nothing: the docs generator's program is `dispatch-command.ts`'s, which
 * imports this module and holds no `@legion/cipher-client` source. So the help writes out the variables and the
 * command that `@legion/cipher-client` names, the scopes a Dispatch sign-in may ask for
 * (`DISPATCH_SIGN_IN_SCOPES`) and the reason's bound (`BROKER_REQUEST_REASON_MAX`) that
 * `@legion/contracts` names.
 */

/** The login's command word. */
export const LOGIN_COMMAND = "login";

/** What `dispatch --help` lists for the login: the first sentence of its help. */
export const LOGIN_SENTENCE =
  "Sign this machine in to the secrets broker, or request a scoped Dispatch sign-in.";

/** What `dispatch login --help` prints. */
export function loginHelp(): string {
  return [
    "Usage: dispatch login --device [--person <address>] [--scope <list>] [--reason <text>]",
    "",
    LOGIN_SENTENCE,
    "",
    "Use a machine login on a machine without its own broker identity, such as a laptop.",
    "Use --scope for a Dispatch sign-in for a session or tool, if the broker supports it.",
    "A Dispatch sign-in can write in Dispatch and use Envoy as its own session within the person's projects.",
    "Its tokens carry only the scopes the person approves. They cannot approve requests.",
    "The sign-in enrolls no session and reads no secret.",
    "If the approver is a restricted member, sign in on the Dispatch website instead of using --scope.",
    "The broker refuses to exchange a restricted member's scoped login for a token.",
    "To get a token from a restricted member's machine login, set AGENT_SECRETS_PROJECTS to exactly one project.",
    "",
    "Open the page the command prints and enter the code while signed in to Dispatch.",
    "The person named by --person or AGENT_SECRETS_PERSON selects which requested scopes to approve.",
    "",
    "The command saves the approved login in AGENT_SECRETS_DEVICE_LOGIN_FILE (default ~/.config/legion/device-login.json) with mode 0600.",
    "It replaces any login at that path. Use separate files to keep a machine login and a Dispatch sign-in.",
    "Set AGENT_SECRETS_MACHINE_IDENTITY=device-login for new sessions to use the saved login.",
    "Start a new session with a new ID after replacing a login or changing scopes.",
    "A running session refuses a replacement. The broker can refuse an old session ID under a different identity.",
    "",
    "Flags:",
    "  --device",
    "      Required. Request a device code from the secrets broker.",
    "  --person <address>",
    "      Use the approver's Dispatch email address. The default is AGENT_SECRETS_PERSON.",
    "  --scope <list>",
    "      Request these scopes as a comma-separated list. Omit the flag for a machine login.",
    "        person        Act as the person.",
    "        p0            Make work P0, including by filing or moving it under a P0 issue.",
    "                      This also covers clearing a priority so the issue inherits P0.",
    "                      The approver must select p0. The page leaves it clear by default.",
    "        issue-create  Create issues within existing project access. This does not grant the person scope.",
    "      Use --scope none to request no scopes. Do not combine none with another scope.",
    "  --reason <text>",
    "      Name the session or tool in at most 400 characters.",
    "",
    "Set AGENT_SECRETS_URL to the broker's address. No Dispatch host or session is required.",
    "",
    "Exit codes:",
    "  0  The command saved the approved login.",
    "  1  The broker did not answer or refused the request, the person denied it, the code expired, or saving failed.",
    "  2  The arguments or local settings are invalid. The command makes no request.",
    "",
    "Example: dispatch login --device --person ada@example.com --scope person",
    "",
  ].join("\n");
}
