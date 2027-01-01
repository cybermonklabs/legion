import { Fragment, type ReactNode } from "react";

import { FixedTimestamp, useRelativeTimeTick } from "../../components/list/age";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { ItemChip } from "./ItemChip";
import { buildReferencePath } from "./routes";
import { instantOf, saysAgo, timeLinkIssue, zonedTimeTitle } from "./time-link";

const TIME_LINK = /\[([^[\]\n]*)\]\(\s*(dispatch-time:[^)\s]*)\s*\)/giu;

export function timeWords(markdown: string): string {
  return markdown.replace(TIME_LINK, (_link, words: string) => words);
}

export function AgoWords({ at }: { readonly at: string }): ReactNode {
  useRelativeTimeTick();
  return relativeTimeLabel(new Date(at), Date.now()) ?? at;
}

function AgentTime({
  ago,
  instant,
  words,
}: {
  readonly ago: boolean;
  readonly instant: string | undefined;
  readonly words: string;
}): ReactNode {
  const hover = instant === undefined ? undefined : zonedTimeTitle(new Date(instant));
  const issue = timeLinkIssue(words);
  const shown =
    issue === undefined ? (
      words
    ) : (
      <a className="inline-flex max-w-full" href={buildReferencePath(issue)}>
        <ItemChip hover={hover} issue={issue.key} />
      </a>
    );
  if (instant === undefined) return shown;
  return (
    <FixedTimestamp at={instant} title={hover}>
      {ago && issue === undefined ? <AgoWords at={instant} /> : shown}
    </FixedTimestamp>
  );
}

export function TimedWords({ text }: { readonly text: string }): ReactNode {
  const parts: ReactNode[] = [];
  let at = 0;
  for (const link of text.matchAll(TIME_LINK)) {
    parts.push(
      <Fragment key={link.index}>
        {text.slice(at, link.index)}
        <AgentTime
          ago={saysAgo(link[2] ?? "")}
          instant={instantOf(link[2] ?? "")}
          words={link[1] ?? ""}
        />
      </Fragment>
    );
    at = link.index + link[0].length;
  }
  if (parts.length === 0) return text;
  parts.push(text.slice(at));
  return parts;
}
