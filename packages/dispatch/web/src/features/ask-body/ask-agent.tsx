import type { Actor, AskResolution } from "@legion/contracts";
import type { ReactNode } from "react";
import type { AgentNames } from "../conversation/CachedAuthor";
import { AgentName, AskResolutionLine, askResolutionParts, useAgentText } from "../refs/AgentName";
import { authored, type TextMarks } from "./ask-text";

export const BYLINE_NAME =
  "flex min-w-0 items-center [&_a]:block [&_a]:min-w-0 [&_a]:truncate [&_a]:py-0! [&>[data-agent-attribution]]:whitespace-pre! [&>[role=img]]:order-last [&>[role=img]]:mr-0 [&>[role=img]]:ml-1 [&>[role=img]]:shrink-0";

export function AskAgent({
  actor,
  agentNames,
  inline,
  marks,
}: {
  actor: Actor;
  agentNames: AgentNames;
  inline?: boolean;
  marks?: TextMarks;
}): ReactNode {
  return agentNames === "live" ? (
    <AgentName actor={actor} inline={inline} />
  ) : (
    <CachedAgent actor={actor} marks={marks} />
  );
}

function CachedAgent({ actor, marks }: { actor: Actor; marks: TextMarks | undefined }): ReactNode {
  return authored(marks, useAgentText(actor).label(actor));
}

export function AskResolutionActor({
  agentNames,
  resolution,
}: {
  agentNames: AgentNames;
  resolution: AskResolution;
}): ReactNode {
  return agentNames === "live" ? (
    <AskResolutionLine resolution={resolution} />
  ) : (
    <CachedResolution resolution={resolution} />
  );
}

function CachedResolution({ resolution }: { resolution: AskResolution }): ReactNode {
  const agentText = useAgentText(resolution);
  return askResolutionParts({ ...resolution, reason: "" })
    .map((part) => agentText.part(part))
    .join("");
}
