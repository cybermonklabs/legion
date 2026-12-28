import { Fragment, type ReactNode } from "react";

import { FixedTimestamp, timeTitle } from "../../components/list/age";
import { ItemChip } from "./ItemChip";
import { buildReferencePath } from "./routes";
import { instantOf, timeLinkIssue } from "./time-link";

const TIME_LINK = /\[([^[\]\n]*)\]\(\s*(dispatch-time:[^)\s]*)\s*\)/giu;

export function timeWords(markdown: string): string {
  return markdown.replace(TIME_LINK, (_link, words: string) => words);
}

function AgentTime({
  instant,
  words,
}: {
  readonly instant: string | undefined;
  readonly words: string;
}): ReactNode {
  const hover = instant === undefined ? undefined : timeTitle(new Date(instant));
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
      {shown}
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
        <AgentTime instant={instantOf(link[2] ?? "")} words={link[1] ?? ""} />
      </Fragment>
    );
    at = link.index + link[0].length;
  }
  if (parts.length === 0) return text;
  parts.push(text.slice(at));
  return parts;
}
