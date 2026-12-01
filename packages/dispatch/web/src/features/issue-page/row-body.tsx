import { type ComponentProps, type ReactNode, useMemo, useRef } from "react";

import { MarkdownBody, paintBlock, paintBlockInSlices, paintInline } from "../refs/MarkdownBody";
import { markdownClassName } from "../refs/markdown-engine";
import { hostDrawsMarkup, hostLinksReferences, useReferenceHost } from "../refs/reference-host";
import { RecordIssue } from "../refs/role-holders";
import { readTextReferences } from "../refs/text-references";
import { useRenderedMarkdown } from "../refs/useRenderedMarkdown";
import type { TextReferences } from "../refs/useTextReferences";

/**
 * The body a row draws a text with, built on today's renderer, unchanged (`MarkdownBody`,
 * `useRenderedMarkdown`): a body whose words name no key, no prefix and no `#id` - a row's own
 * words, which it links itself (`RowText.tsx`'s `referenceText=""`), and almost every option and
 * answer of an ask - is painted as today's body paints it, with no read at all. Today's body reads
 * what its words could name in every body (`useTextReferences`): the projects list and three
 * query observers that watch no query in a body that names nothing, four subscriptions a body,
 * repeated by every row of a view, which its mount made and its leave took down again (the
 * architect's ruling on the leave's split). Such a body has nothing for those reads to answer: its
 * references are the ones its words resolve on their own (`readTextReferences`), which is all
 * today's body links it by.
 *
 * Every other body is today's: one whose words name a key, a prefix or a `#id`, which its own reads
 * answer; a body of a host that draws no markup; and a block whose host draws a body's reference
 * cards under it, which today's body draws (`UnfurlRead`). It paints with today's painters,
 * imported from today's body (`MarkdownBody.tsx`'s `paintBlock`, `paintBlockInSlices` and
 * `paintInline`), so the two bodies paint by one code.
 */

/** What a body's props are: today's (`MarkdownBody`). */
type BodyProps = ComponentProps<typeof MarkdownBody>;

/** No issue key the body's reads found to exist, no prefix resolved and no question map: what a
 *  body that names nothing is linked by, as today's body links it while its reads answer
 *  nothing (`useTextReferences`). */
const NO_ISSUES: readonly string[] = [];
const NO_ITEMS: Readonly<Record<string, string>> = {};
const NO_QUESTIONS: Readonly<Record<string, string>> = {};

/**
 * `Body` - today's renderer, `MarkdownBody` - as a row draws a text with it: with no read where
 * the text names nothing that a read answers (`RowBody`), and as `Body` itself everywhere else.
 * The text read for references is `referenceText` where the caller names one, else `markdown`,
 * as today's body reads it.
 *
 * The body it answers is one component: it is the painted body itself, which runs its hooks in
 * every render, and draws `Body` as its child only where the words name a key, a prefix or an
 * `#id`, a host draws no markup, or a block's host draws a body's reference cards under it. Its
 * painter then paints an empty text into an element of no page (`idleRoot`), which `Body`'s own
 * painter does the work of.
 */
export function readsOnlyWhereNamed(
  Body: (props: BodyProps) => ReactNode
): (props: BodyProps) => ReactNode {
  return function RowBody(props: BodyProps): ReactNode {
    const {
      elementTiming,
      markdown,
      onRendered,
      referenceText = markdown,
      softBreaks = "space",
      source,
      tree,
      variant = "block",
    } = props;
    const host = useReferenceHost();
    const origin = window.location.origin;
    // The first reading today's body makes of the text, which says what its reads would ask.
    const written = useMemo(
      () => readTextReferences(referenceText, { origin }),
      [origin, referenceText]
    );
    const { keys, prefixes, questions } = written.needs;
    const plain =
      hostDrawsMarkup(host) &&
      keys.length === 0 &&
      prefixes.length === 0 &&
      !questions &&
      // A block of the whole text it links, in a host that links references, draws the cards of
      // a body that is nothing but references under itself: today's body draws them.
      (variant === "inline" || !(hostLinksReferences(host) && referenceText === markdown));
    // One ref per tag, since a `<div>` and a `<span>` type their refs differently.
    const blockRoot = useRef<HTMLDivElement>(null);
    const inlineRoot = useRef<HTMLSpanElement>(null);
    // Where `Body` draws the text, the painter's element: one of no page, made once.
    const idleRoot = useRef<HTMLElement | null>(null);
    if (!plain && idleRoot.current === null) idleRoot.current = document.createElement("span");
    const inline = variant === "inline";
    // Linked by the references its words resolve on their own (`written`), the reading today's
    // body links such a text by.
    const references = useMemo((): TextReferences => {
      const cited = new Set<string>();
      for (const reference of written.references) {
        if (reference.reference !== undefined) {
          cited.add(reference.reference);
        }
      }
      return {
        cited,
        facts: { issues: NO_ISSUES, items: NO_ITEMS, origin, questions: NO_QUESTIONS },
        reading: written,
        written,
      };
    }, [origin, written]);
    const { isFallback, isPending, portals } = useRenderedMarkdown(
      plain ? (inline ? inlineRoot : blockRoot) : idleRoot,
      plain ? markdown : "",
      plain ? tree : undefined,
      inline ? paintInline : paintBlock,
      plain
        ? {
            elementTiming,
            pictures: variant,
            onRendered,
            paintInSlices: inline ? undefined : paintBlockInSlices,
            references,
            softBreaks,
          }
        : { pictures: variant, references, softBreaks }
    );
    if (!plain) return <Body {...props} />;
    // Each reference drawn in the body reads its role by the issue the record is on, and by no
    // issue for a text that is no record's (`RecordIssue`); a body that draws none holds no
    // provider for them.
    const links =
      Array.isArray(portals) && portals.length === 0 ? null : (
        <RecordIssue.Provider value={source?.issue}>{portals}</RecordIssue.Provider>
      );
    if (inline) {
      return (
        <span
          className={markdownClassName}
          data-markdown-fallback={isFallback || undefined}
          data-markdown-pending={isPending || undefined}
          ref={inlineRoot}
        >
          {links}
        </span>
      );
    }
    return (
      <div
        className={`${markdownClassName} max-w-none`}
        data-markdown-fallback={isFallback || undefined}
        data-markdown-pending={isPending || undefined}
        ref={blockRoot}
      >
        {links}
      </div>
    );
  };
}

/** Today's body as a row draws a text with it (`readsOnlyWhereNamed`): an ask's options and the
 *  options an answer chose (`NodeRow.tsx`). */
export const RowBody = readsOnlyWhereNamed(MarkdownBody);
