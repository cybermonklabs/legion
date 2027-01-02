import type { Actor } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { createContext, type ReactNode, useContext, useMemo } from "react";
import { issueAsksQuery } from "../../api/queries";
import { AgentName } from "../refs/AgentName";
import type { ConversationNode } from "./conversation-wire";
import { usePublishTreeNames } from "./tree-published";

const TreeTitles = createContext<ReadonlyMap<string, string>>(new Map());

function titleOf(actor: Actor | null | undefined): readonly [string, string] | undefined {
  const title = actor?.kind === "session" ? actor.origin?.session_title?.trim() : undefined;
  return actor == null || title === undefined || title === "" ? undefined : [actor.id, title];
}

export function useTreeNames(
  issueKey: string,
  nodes: readonly ConversationNode[]
): ReadonlyMap<string, string> {
  usePublishTreeNames(issueKey, nodes);
  const asks = useQuery(issueAsksQuery(issueKey)).data;
  return useMemo(() => {
    const titles = new Map<string, string>();
    const keep = (actor: Actor | null | undefined) => {
      const pair = titleOf(actor);
      if (pair !== undefined && !titles.has(pair[0])) titles.set(pair[0], pair[1]);
    };
    for (const ask of asks ?? []) {
      keep(ask.author);
      keep(ask.last_reply?.author);
    }
    for (const node of nodes) {
      for (const author of node.author) keep(author);
      keep(node.answer?.by);
      keep(node.rejected_by);
      keep(node.withdrawn_by);
      keep(node.deleted_by);
      keep(node.resolution?.by);
    }
    return titles;
  }, [asks, nodes]);
}

export function TreeTitlesProvider({
  titles,
  children,
}: {
  readonly titles: ReadonlyMap<string, string>;
  readonly children: ReactNode;
}): ReactNode {
  return <TreeTitles.Provider value={titles}>{children}</TreeTitles.Provider>;
}

function namedBy(actor: Actor, titles: ReadonlyMap<string, string>): Actor {
  const known = titleOf(actor) === undefined ? titles.get(actor.id) : undefined;
  return known === undefined
    ? actor
    : { ...actor, origin: { ...actor.origin, session_title: known } };
}

export function NodeActor({
  actor,
  className,
}: {
  readonly actor: Actor;
  readonly className?: string;
}): ReactNode {
  const named = namedBy(actor, useContext(TreeTitles));
  return <AgentName actor={named} className={className} kind="static" />;
}
