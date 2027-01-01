import type { ReactNode } from "react";

import { pageKindTag, pageStateText } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { NodeGlyph } from "../issue-page/NodeGlyph";
import { shortDay } from "../issue-page/node-time";
import { authorText, freeze, pageChrome } from "../issue-page/page-structure";
import { type AuthorKind, CONTROL_LABELS, GLYPH_TOKENS } from "../issue-page/page-words";
import { EditedMark } from "../refs/PostMarks";

export const EDITED_MARKS: Readonly<Record<string, string>> = freeze({
  "data-node-edited": "",
  ...pageChrome,
});

export interface RowLabelPlace {
  readonly box: string;
  readonly line: string;
  readonly state: string;
}

export interface RowLabelKind {
  readonly name: string;
  readonly tone: keyof typeof pageKindTag;
  readonly glyph?: string | undefined;
}

export interface RowLabelAuthor {
  readonly kind: Exclude<AuthorKind, "unknown">;
  readonly name: string;
  readonly strong: boolean;
}

export interface RowLabelState {
  readonly value: string;
  readonly word: string;
  readonly by?: string | undefined;
  readonly at?: string | undefined;
  readonly glyph?: string | undefined;
  readonly tone?: keyof typeof pageStateText | undefined;
}

export function RowLabel({
  place,
  kind,
  children,
  author,
  at,
  editedAt,
  state,
  unsure = false,
  marks,
}: {
  readonly place: RowLabelPlace;
  readonly kind?: RowLabelKind | undefined;
  readonly children?: ReactNode;
  readonly author?: RowLabelAuthor | undefined;
  readonly at?: string | null | undefined;
  readonly editedAt?: string | null | undefined;
  readonly state?: RowLabelState | undefined;
  readonly unsure?: boolean;
  readonly marks?: Readonly<Record<string, string>>;
}): ReactNode {
  const time = at == null ? "" : shortDay(at);
  const stateDay = state?.at === undefined ? "" : shortDay(state.at);
  return (
    <div className={`${place.box} ${pageQuietText}`} data-node-margin="" {...marks}>
      <div className={place.line} data-node-margin-line="">
        {children === undefined ? null : <span data-node-tag="">{children}</span>}
        {kind === undefined ? null : (
          <span
            className={`inline-flex items-baseline gap-1 font-semibold whitespace-nowrap ${pageKindTag[kind.tone]}`}
            data-node-tag=""
          >
            {kind.glyph === undefined ? null : (
              <NodeGlyph className="size-3 shrink-0 self-center" token={kind.glyph} />
            )}
            <span {...pageChrome}>{kind.name}</span>
          </span>
        )}
        {author === undefined && time === "" ? null : (
          <span className="min-w-0 [overflow-wrap:anywhere]" data-node-byline="">
            {author === undefined ? null : (
              <span
                className="inline-flex items-baseline gap-1"
                data-author-kind={author.kind}
                data-node-author=""
              >
                <NodeGlyph
                  className="size-3 shrink-0 self-center"
                  token={GLYPH_TOKENS.authors[author.kind]}
                />
                <span
                  className={author.strong ? `font-semibold ${pageInkText}` : ""}
                  {...authorText}
                >
                  {author.name}
                </span>
              </span>
            )}
            {time === "" ? null : (
              <>
                {author === undefined ? null : <span {...pageChrome}> · </span>}
                <span className="whitespace-nowrap" data-node-time="" {...authorText}>
                  {time}
                </span>
              </>
            )}
            <EditedMark at={editedAt} className="whitespace-nowrap" marks={EDITED_MARKS} />
          </span>
        )}
      </div>
      {state === undefined && !unsure ? null : (
        <div className={place.state}>
          {state === undefined ? null : (
            <span
              className={`inline-flex items-baseline gap-1 ${state.tone === undefined ? "" : pageStateText[state.tone]}`}
            >
              {state.glyph === undefined ? null : (
                <NodeGlyph className="size-3 shrink-0 self-center" token={state.glyph} />
              )}
              <span data-node-state={state.value} {...pageChrome}>
                {state.word}
                {state.by === undefined ? null : (
                  <>
                    {" "}
                    <span data-node-state-by="" {...authorText}>
                      {state.by}
                    </span>
                  </>
                )}
                {stateDay === "" ? null : (
                  <>
                    {" · "}
                    <span className="whitespace-nowrap" data-node-state-time="" {...authorText}>
                      {stateDay}
                    </span>
                  </>
                )}
              </span>
            </span>
          )}
          {unsure ? (
            <span data-node-unsure="" {...pageChrome}>
              {CONTROL_LABELS.unsure}
            </span>
          ) : null}
        </div>
      )}
    </div>
  );
}
