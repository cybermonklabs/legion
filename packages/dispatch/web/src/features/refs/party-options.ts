import type { IssueCollaboratorAgent } from "../../api/types";
import type { AgentText } from "./AgentName";
import type { AgentRow } from "./agent-registry";
import { REF_PICKER_DEFAULT_WORDS, type RefPickerWords } from "./ref-picker";
import { recordedRoles, roleHolders } from "./role-holders";

/**
 * The parties a box can address: the live sessions, the roles their holders carry, and the
 * issue's Legion roles nobody holds now. One list, read by the shared text field's delivery
 * modes (`MentionComposer.tsx`) and by the reference picker's party rows (`useRefPicker.ts`),
 * so a session offered as a mention and the same session offered as a reference can never be
 * two different rules about who is running. The roles are the two sets that make a role known
 * (`role-holders.ts`), which the renderer links a role reference by, so a role offered here is
 * one its mention links: this module adds only each option's words.
 *
 * A module of its own rather than part of the field: the field hosts the picker, so the picker
 * cannot read these from the field without the two importing each other (`noImportCycles`).
 *
 * It costs no read of its own: the pair of sources is a registry read the host holds - the full
 * list while a picker or the mention options are open (`useAgentRows`), else the states of the
 * parties a draft names (`useAgentStates`) - and the issue's collaborators, both already fetched.
 *
 * The host supplies `useAgentText().cached`, which resolves registry titles without registering
 * candidates before the picker filters them. Drawn references and addressed parties hold their
 * own names.
 */
export interface MentionOption {
  readonly capabilities: readonly string[];
  /** The detail line's words, which the filter matches too: a running session's directory, or,
   *  for a role no live agent holds, the role and that it is not running. */
  readonly detail: string;
  /** The name of the session the option is, or of the one holding its role, as `useAgentText`
   *  gives it: the filter matches it, and a role option's detail tooltip names it. */
  readonly holder: string;
  /** When the session the option names was last seen, ISO (`last_seen` is epoch milliseconds):
   *  the picker draws it after `detail` as a relative `<Timestamp>`, the exact time on its
   *  `title` (`RefRowDetail`), and it is no search term. Undefined for a role nobody is running,
   *  which has no session running to have been seen, and for a live session the states read
   *  lists, which carries no seen time. */
  readonly lastSeen?: string;
  /** The session the option is, or, for a role, the session holding it (the newest one for a
   *  role nobody holds): `AgentName` draws it. */
  readonly sessionId: string;
  /** That session's title as the agent list gave it: its name when the registry cache has none. */
  readonly sessionTitle: string;
  readonly target: string;
  /** The text the mention inserts (`@Title`) and the option's accessible name: a role's name, or
   *  the session's name as `useAgentText` gives it. */
  readonly title: string;
}

/** A row of either registry read, by the fields an option reads: the full list's rows each have a
 *  `last_seen`, the states read's live rows none. */
type OptionRow = Pick<
  AgentRow,
  "capabilities" | "dir" | "last_seen" | "roles" | "session_id" | "title"
>;

/** The option of `agent`'s session, addressed `target` and named `title`: its seen time none
 *  for a row the read gave none. */
function optionOf(
  agent: OptionRow,
  text: Pick<AgentText["cached"], "sessionText">,
  target: string,
  title: string
): MentionOption {
  return {
    capabilities: agent.capabilities ?? [],
    detail: agent.dir,
    holder: text.sessionText(agent.session_id, agent.title),
    ...(agent.last_seen === null ? {} : { lastSeen: new Date(agent.last_seen).toISOString() }),
    sessionId: agent.session_id,
    sessionTitle: agent.title,
    target,
    title,
  };
}

/** The newest seen first, then by title; a row seen at no time after every row seen at one. */
function bySeen(left: OptionRow, right: OptionRow): number {
  if (left.last_seen !== right.last_seen) {
    if (left.last_seen === null) return 1;
    if (right.last_seen === null) return -1;
    return right.last_seen - left.last_seen;
  }
  return left.title.localeCompare(right.title);
}

function roleOptions(
  agents: readonly OptionRow[],
  text: Pick<AgentText["cached"], "sessionText">
): MentionOption[] {
  return [...roleHolders(agents).entries()]
    .sort(([left], [right]) => {
      const leftController = left.includes("controller");
      const rightController = right.includes("controller");
      return leftController === rightController
        ? left.localeCompare(right)
        : leftController
          ? -1
          : 1;
    })
    .map(([role, agent]) => optionOf(agent, text, `role:${role}`, role));
}

export function mentionOptions(
  agents: readonly OptionRow[],
  text: Pick<AgentText["cached"], "sessionText">
): MentionOption[] {
  return [
    ...roleOptions(agents, text),
    ...[...agents]
      .sort(bySeen)
      .map((agent) =>
        optionOf(
          agent,
          text,
          `session:${agent.session_id}`,
          text.sessionText(agent.session_id, agent.title)
        )
      ),
  ];
}

/**
 * The picker's "Not running" options: one per Legion role token the issue's collaborators record
 * (`recordedRoles`) that no live agent holds (`roleHolders`, the set the live role options are),
 * addressed `role:<token>` and drawn by the session `recordedRoles` shows the role by, its newest,
 * so a replaced session is never an option of its own. A role whose newest session the live list
 * names but which no longer claims the role is one of them: nobody holds it, and a comment's
 * mention of it is linked and not told, as of every other role nobody holds.
 *
 * The options keep the server's order, which the collaborators contract states - the registry's
 * agents by role in workflow order, then newest first - each token where the answer first names
 * it (`recordedRoles`), a token every session of which was replaced among them. Each option's
 * detail says, after its role, that nobody running holds it and what a write of the box does with
 * it, in the words the picker draws (`RefPickerWords.stoppedRole`): not told, by a comment's
 * rule, except where the host says otherwise (the ask card's answer box,
 * `REF_PICKER_ASK_ANSWER_WORDS`, whose answer is kept for the role's next session).
 */
export function stoppedRoleOptions(
  live: readonly OptionRow[],
  collaborators: readonly IssueCollaboratorAgent[],
  text: Pick<AgentText["cached"], "sessionText">,
  notRunning: RefPickerWords["stoppedRole"] = REF_PICKER_DEFAULT_WORDS.stoppedRole
): MentionOption[] {
  const held = roleHolders(live);
  return [...recordedRoles(collaborators)]
    .filter(([token]) => !held.has(token))
    .map(([token, agent]) => {
      // The title the server gives is the registry's, else the session's newest stamped one; the
      // name is still `useAgentText`'s, as a live option's holder is.
      const storedTitle = agent.title ?? "";
      return {
        capabilities: [],
        // Not running, so a comment's mention of it is refused rather than kept for its next
        // session, and an answer is kept: the line says which, in the host's words.
        detail: `${agent.legion.role} · ${notRunning}`,
        holder: text.sessionText(agent.session_id, storedTitle),
        sessionId: agent.session_id,
        sessionTitle: storedTitle,
        target: `role:${token}`,
        title: token,
      };
    });
}
