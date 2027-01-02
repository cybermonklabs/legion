import type { IssueCollaboratorAgent } from "@legion/contracts";
import { deliveryCapabilities } from "../conversation/delivery";
import type { AgentText } from "./AgentName";
import type { AgentRow } from "./agent-registry";
import { REF_PICKER_DEFAULT_WORDS, type RefPickerWords } from "./ref-picker";
import { recordedRoles, roleHolders } from "./role-holders";
import { STATE_WORDS } from "./SessionName";

export interface MentionOption {
  readonly capabilities: readonly string[];
  readonly detail: string;
  readonly holder: string;
  readonly lastSeen?: string;
  readonly sessionId: string;
  readonly sessionTitle: string;
  readonly target: string;
  readonly title: string;
}

type OptionRow = Pick<
  AgentRow,
  "capabilities" | "dir" | "from_record" | "last_seen" | "roles" | "session_id" | "state" | "title"
>;

function optionOf(
  agent: OptionRow,
  text: Pick<AgentText["cached"], "sessionText">,
  target: string,
  title: string
): MentionOption {
  return {
    capabilities: deliveryCapabilities(agent),
    detail: agent.dir,
    holder: text.sessionText(agent.session_id, agent.title),
    ...(agent.last_seen === null ? {} : { lastSeen: new Date(agent.last_seen).toISOString() }),
    sessionId: agent.session_id,
    sessionTitle: agent.title,
    target,
    title,
  };
}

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

export function stoppedRoleWords(
  absenceUnknown: boolean | undefined,
  words: RefPickerWords = REF_PICKER_DEFAULT_WORDS
): string {
  return absenceUnknown === false ? words.stoppedRole : (words.marks ?? STATE_WORDS).labels.unknown;
}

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
      const storedTitle = agent.title ?? "";
      return {
        capabilities: [],
        detail: `${agent.legion.role} · ${notRunning}`,
        holder: text.sessionText(agent.session_id, storedTitle),
        sessionId: agent.session_id,
        sessionTitle: storedTitle,
        target: `role:${token}`,
        title: token,
      };
    });
}
