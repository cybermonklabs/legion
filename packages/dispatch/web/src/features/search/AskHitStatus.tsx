import { actorActText } from "@legion/contracts/actor-label";
import {
  badgeLow,
  textMutedOnSelectedCard,
  textPrimaryOnSurface,
} from "@legion/design/theme/classes";
import { textSecondaryOnSurface } from "@legion/design/theme/shell-classes";
import { Fragment, type ReactNode } from "react";
import type { SearchAsk } from "../../api/types";
import { AskResolutionLine } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { Timestamp } from "../refs/Timestamp";
import type { TextSource } from "../refs/text-references";
import { textHead, treeHead } from "../refs/tree-fragment";

function askStateLabel(ask: SearchAsk): string {
  if (ask.state === "open") return "Open";
  if (ask.state === "answered") return "Answered";
  return ask.answer === undefined ? "Closed, no answer" : "Closed after an answer";
}

/** How much of an ask's answer an ask hit carries: about three lines of the row it sits in,
 *  on the scale of the excerpt's 24-word window. The three-line clamp is CSS only, so an answer
 *  left whole (up to 1 MiB) would sit inside the row, which a screen reader then reads as the
 *  row's name from start to end. */
export const ANSWER_PREVIEW_CHARS = 280;

/** Where an ask hit stands, under its excerpt: a badge for its state, who closed it and when,
 *  and its latest answer - who gave it, when, the options chosen, each drawn from the tree of its
 *  label, and the start of its text (`ANSWER_PREVIEW_CHARS`), clamped to three lines. Every part
 *  wraps inside the row, so a long label or name never widens the row it sits in. */
export function AskHitStatus({
  ask,
  muted,
  source,
}: {
  ask: SearchAsk;
  muted: boolean;
  /** The record the hit is - the ask itself, which its answer's text and the labels it chose
   *  are scoped to (`refs.ScopeOf`), so a `#id` in them resolves as it does on the ask's own
   *  card. */
  source?: TextSource;
}): ReactNode {
  const answer = ask.state === "open" ? undefined : ask.answer;
  // `resolution` is on an ask the server resolved alone, so the state and the record are read
  // together: a resolved hit whose record did not come carries no line of its own.
  const resolution = ask.resolution;
  return (
    <div
      className={`mt-1 min-w-0 text-xs ${muted ? textMutedOnSelectedCard : textSecondaryOnSurface}`}
    >
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
        <span className={`rounded-full px-2 py-0.5 font-medium ${badgeLow.bg} ${badgeLow.text}`}>
          {askStateLabel(ask)}
        </span>
        {ask.state === "resolved" && resolution !== undefined ? (
          <span className="min-w-0 [overflow-wrap:anywhere]">
            <AskResolutionLine agent="static" resolution={resolution} /> ·{" "}
            <Timestamp at={resolution.at} />
          </span>
        ) : null}
        {answer === undefined ? null : (
          <span
            className={`min-w-0 [overflow-wrap:anywhere] ${ask.state === "resolved" ? "basis-full" : ""}`}
          >
            {actorActText(answer.user, answer.act)} · <Timestamp at={answer.at} /> ·{" "}
            {(answer.selected ?? []).length === 0 ? (
              "No option chosen"
            ) : (
              <>
                Chose{" "}
                {(answer.selected ?? []).map((label, index) => (
                  <Fragment key={label}>
                    {index === 0 ? null : ", "}
                    {/* Each label is drawn from its own tree, beside it at the same index. Only
                        a server older than `selected_trees` answers a label with no tree, and
                        the renderer then parses it, as it parses every stored text of that
                        server's answers. */}
                    <MarkdownBody
                      markdown={label}
                      source={source}
                      surface="search-ask-chosen-options"
                      tree={answer.selected_trees?.[index]}
                      variant="inline"
                      wholeText
                    />
                  </Fragment>
                ))}
              </>
            )}
          </span>
        )}
      </div>
      {answer === undefined || answer.text === null || answer.text === "" ? null : (
        <MarkdownPreview
          className={`mt-1 ${muted ? textMutedOnSelectedCard : textPrimaryOnSurface}`}
          lines={3}
          markdown={textHead(answer.text, ANSWER_PREVIEW_CHARS)}
          source={source}
          surface="search-ask-status"
          tree={
            answer.text_tree === undefined
              ? undefined
              : treeHead(answer.text_tree, ANSWER_PREVIEW_CHARS)
          }
          wholeText
        />
      )}
    </div>
  );
}
