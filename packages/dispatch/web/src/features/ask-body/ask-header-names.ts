import type { Ask } from "../../api/types";
import { useAgentText } from "../refs/AgentName";

/** The asker's displayed name and tooltip, shared by the header and its early reads. */
export function useAskHeaderAsker(ask: Pick<Ask, "author">): {
  readonly label: string;
  readonly title: string;
} {
  const text = useAgentText(ask.author);
  const label = text.author(ask.author);
  return {
    label,
    title: ask.author.kind === "session" ? `${label} · ${ask.author.id}` : label,
  };
}
