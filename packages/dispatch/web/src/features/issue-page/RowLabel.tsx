import { shortDay } from "@legion/design/forms";
import type { ReactNode } from "react";

import { pageKindTag, pageStateText } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { EditedMark } from "../refs/PostMarks";
import { NodeGlyph } from "./NodeGlyph";
import { authorText, freeze, pageChrome } from "./page-structure";
import { type AuthorKind, GLYPH_TOKENS } from "./page-words";

const EDITED_MARKS: Readonly<Record<string, string>> = freeze({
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
  readonly glyphUnnamed?: boolean | undefined;
  readonly plain?: boolean | undefined;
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
  readonly glyph?: string | undefined;
  readonly glyphUnnamed?: boolean | undefined;
  readonly tone?: keyof typeof pageStateText | undefined;
}

export function StateWord({ state }: { readonly state: RowLabelState }): ReactNode {
  return (
    <span
      className={`inline-flex items-baseline gap-1 ${state.tone === undefined ? "" : pageStateText[state.tone]}`}
    >
      {state.glyph === undefined ? null : (
        <NodeGlyph
          className="size-3 shrink-0 self-center"
          token={state.glyph}
          unnamed={state.glyphUnnamed}
        />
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
      </span>
    </span>
  );
}

/** The label's box, which holds its first line and, under it, its state. */
export function RowLabelBox({
  place,
  marks,
  children,
}: {
  readonly place: RowLabelPlace;
  readonly marks?: Readonly<Record<string, string>> | undefined;
  readonly children: ReactNode;
}): ReactNode {
  return (
    <div className={`${place.box} ${pageQuietText}`} data-node-margin="" {...marks}>
      {children}
    </div>
  );
}

/** The label's first line: its kind, then its author and day. `children` stand before them. */
export function RowLabelLine({
  place,
  kind,
  children,
  author,
  at,
  editedAt,
}: {
  readonly place: RowLabelPlace;
  readonly kind?: RowLabelKind | undefined;
  readonly children?: ReactNode;
  readonly author?: RowLabelAuthor | undefined;
  readonly at?: string | null | undefined;
  readonly editedAt?: string | null | undefined;
}): ReactNode {
  const time = at == null ? "" : shortDay(at);
  return (
    <div className={place.line} data-node-margin-line="">
      {children === undefined ? null : <span data-node-tag="">{children}</span>}
      {kind === undefined ? null : (
        <span
          className={`inline-flex items-baseline gap-1 whitespace-nowrap ${kind.plain === true ? "" : "font-semibold"} ${pageKindTag[kind.tone]}`}
          data-node-tag=""
        >
          {kind.glyph === undefined ? null : (
            <NodeGlyph
              className="size-3 shrink-0 self-center"
              token={kind.glyph}
              unnamed={kind.glyphUnnamed}
            />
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
              <span className={author.strong ? `font-semibold ${pageInkText}` : ""} {...authorText}>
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
  );
}

/** The label's second line, where its state stands. */
export function RowLabelStateLine({
  place,
  children,
}: {
  readonly place: RowLabelPlace;
  readonly children: ReactNode;
}): ReactNode {
  return <div className={place.state}>{children}</div>;
}

/**
 * Stacks what it holds in one cell: `RowLabelRoom`, drawn invisible, and the shown state over it,
 * so the cell is as wide and as high as the widest thing that can stand there.
 */
export function RowLabelStack({ children }: { readonly children: ReactNode }): ReactNode {
  return <span className="grid items-center justify-items-end">{children}</span>;
}

export function RowLabelRoom({ children }: { readonly children: ReactNode }): ReactNode {
  return (
    <span aria-hidden className="invisible col-start-1 row-start-1 grid justify-items-end">
      {children}
    </span>
  );
}

export function RowLabelShown({ children }: { readonly children: ReactNode }): ReactNode {
  return <span className="col-start-1 row-start-1 flex items-center">{children}</span>;
}
