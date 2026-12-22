import type { DispatchReadingSurface } from "@legion/contracts";
import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { referenceSpans, trimReference } from "@legion/contracts/reference-spans";
import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";
import { api } from "../../api/client";
import { dispatchOrigins } from "../../api/origins";
import { GITHUB } from "../../api/queries";
import { cardHoverBorder } from "../../theme/classes";
import {
  borderDefault,
  linkText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MarkdownPreview } from "./MarkdownPreview";
import { DeletedBody, EditedMark } from "./PostMarks";
import { ReferenceHostIs } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useReferenceHref, useReferenceTarget } from "./reference-target";
import { buildDispatchReference, type DispatchReferenceRoute, referenceHref } from "./routes";
import { targetTextIsWhole } from "./target-text-extent";
import { WHOLE_TEXT } from "./task-comments";
import {
  readTextReferences,
  type TextReading,
  type TextReference,
  type TextSource,
} from "./text-references";
import { useTextReferences } from "./useTextReferences";

interface UnfurlProps {
  body: string;
  /** The record the body's text is, whose document a `#id` in it names a question block of
   *  (`TextSource`); without one a `#id` names nothing, so a body holding one shows no card. */
  source?: TextSource;
  /** The row of the reading list these cards are drawn on (`DISPATCH_READING_SURFACES`). The
   *  cards draw nothing from it: it names the surface a mount draws, which is how the list's
   *  unit test ties each mount to its row (`surface-lists.test.ts`). */
  surface?: DispatchReadingSurface;
}

interface GitHubIssue {
  body?: string | null;
  title?: string;
}

/** The look of a card's body, two rendered lines of what the target says, formatted, then cut.
 *  A GitHub body is a text Dispatch does not store, so it carries no tree and is parsed. Each
 *  card mounts its own body, since each is its own row of the reading list. */
const CARD_BODY_CLASS = `mt-1 ${textSecondaryOnSurface}`;

/** The record a Dispatch card's body is: the target's own text, named by the reference that
 *  resolved it. An ask, a comment and an issue message each write their id in the reference,
 *  whether it names an issue's or a project document's. A document's own text is named by its
 *  artifact id, which no reference writes - a reference writes a slug - so that card's body
 *  draws as no record's and a `#id` in it names nothing. */
function cardRecord(route: DispatchReferenceRoute): TextSource | undefined {
  if (route.kind === "ask" || route.kind === "comment" || route.kind === "message") {
    return { id: route.id, issue: route.key, kind: route.kind };
  }
  if (route.kind === "document" && route.item !== undefined) {
    return { id: route.item.id, issue: undefined, kind: route.item.kind };
  }
  return undefined;
}

/** The card for one Dispatch reference: the route it resolved to, its `dispatch://` form (the
 *  card's identity), and the reference as the body wrote it, which the card shows while the
 *  target's title loads and for a target that has none. A card is made only of a body that is
 *  one reference and nothing else (`referenceCard`), so what the body wrote is one reference -
 *  an address, an issue key or a `#id` - and never a link's words: a name, drawn as the
 *  characters it is. */
interface DispatchCard {
  readonly reference: string;
  readonly route: DispatchReferenceRoute;
  readonly text: string;
}

interface GitHubReference {
  readonly href: string;
  readonly path: string;
}

/** The one card a body of one reference shows: a Dispatch target's, or a GitHub issue's or pull
 *  request's. */
type ReferenceCard =
  | { readonly dispatch: DispatchCard; readonly github?: undefined }
  | { readonly dispatch?: undefined; readonly github: GitHubReference };

/** A Dispatch reference's card: its title, and under it what the target says. A post its author
 *  edited carries ` · edited` after its title, as its byline does. A post its author deleted
 *  has neither title nor text left, so the deleted line is the card's title and nothing is drawn
 *  under it; it never falls back to the words the body wrote, which would read as the post's. */
function DispatchUnfurl({ card }: { card: DispatchCard }): ReactNode {
  const { title, deleted, description, descriptionTree, edited } = useReferenceTarget(card.route, {
    text: true,
  });
  const href = useReferenceHref(card.route);

  // The card is the one link: everything drawn inside it reads as a link and is none.
  return (
    <ReferenceHostIs host="control">
      <a
        className={`block rounded-lg border px-3 py-2 text-sm ${surfaceMutedBg} ${borderDefault} ${cardHoverBorder}`}
        href={href}
      >
        {deleted === null ? (
          <>
            <span className={`block font-medium ${linkText}`}>
              {/* The reading list's `reference-card-words`. */}
              {title ?? card.text}
              <EditedMark at={edited} className={`font-normal ${textMutedOnSurfaceMuted}`} />
            </span>
            {description === undefined ? null : (
              // A block of a document, a comment or a message is a piece cut from inside a whole
              // text; every other target's text, a part of an ask's among them, is a whole
              // stored text (`targetTextIsWhole`).
              <MarkdownPreview
                taskComments={WHOLE_TEXT}
                className={CARD_BODY_CLASS}
                lines={2}
                markdown={description}
                source={cardRecord(card.route)}
                surface="dispatch-reference-card"
                tree={descriptionTree}
                wholeText={targetTextIsWhole(card.route)}
              />
            )}
          </>
        ) : (
          <DeletedBody className="block font-medium" deleted={deleted} />
        )}
      </a>
    </ReferenceHostIs>
  );
}

/** The card of a GitHub issue or pull-request URL the body wrote, `href`, read from GitHub's own
 *  API at `path`. Why it is drawn this way is the reading list's `github-reference-card`
 *  (`DISPATCH_READING_SURFACES`). */
function GitHubUnfurl({
  href,
  path,
  bodyRoot,
}: {
  href: string;
  path: string;
  bodyRoot: RefObject<HTMLElement | null> | undefined;
}): ReactNode {
  const issue = useQuery({
    ...GITHUB,
    queryKey: ["github", path],
    queryFn: async () => (await api.githubRest(path)).json() as Promise<GitHubIssue>,
  });
  const failedWithoutPreview = issue.isError && issue.data === undefined;
  const [hasBodyLink, setHasBodyLink] = useState(false);
  useLayoutEffect(() => {
    const body = bodyRoot?.current;
    if (!failedWithoutPreview || body == null) return;
    const target = new URL(href, body.baseURI).href;
    const check = () => {
      for (const link of body.querySelectorAll<HTMLAnchorElement>("a[href]")) {
        if (link.href === target) {
          setHasBodyLink(true);
          return;
        }
      }
      setHasBodyLink(false);
    };
    // Markdown may finish painting after the failed request, or repaint without the anchor.
    const observer = new MutationObserver(check);
    observer.observe(body, {
      attributes: true,
      attributeFilter: ["href"],
      childList: true,
      subtree: true,
    });
    check();
    return () => observer.disconnect();
  }, [bodyRoot, failedWithoutPreview, href]);
  if (failedWithoutPreview && hasBodyLink) return null;
  return (
    <ReferenceHostIs host="control">
      <section aria-label="References" className="mt-3 space-y-2">
        <a
          className={`block rounded-lg border px-3 py-2 text-sm ${surfaceMutedBg} ${borderDefault} ${cardHoverBorder}`}
          href={href}
          rel="noreferrer"
          target="_blank"
        >
          <span className={`block font-medium ${linkText}`}>{issue.data?.title ?? href}</span>
          {issue.data?.body === undefined ||
          issue.data.body === null ||
          issue.data.body.trim() === "" ? null : (
            // No `source`: a GitHub issue's body is no record of Dispatch's reference graph
            // (`DISPATCH_READING_SURFACES`, `github-reference-card`).
            <MarkdownPreview
              taskComments={WHOLE_TEXT}
              className={CARD_BODY_CLASS}
              lines={2}
              markdown={issue.data.body}
              surface="github-reference-card"
              wholeText
            />
          )}
        </a>
      </section>
    </ReferenceHostIs>
  );
}

/** One reference-shaped word of a body: a reference the one reader found, or a GitHub issue or
 *  pull-request URL, which it leaves alone and this module reads itself. */
interface ReferenceWord {
  readonly start: number;
  readonly end: number;
  readonly reference?: TextReference;
  readonly github?: GitHubReference;
}

const whitespaceOnly = /^\s*$/;

/** The run of non-whitespace right after a reference: what the word holding it ends with. It
 *  is read where the reference ends (sticky), so a body of many references costs one pass and
 *  not a copy of the rest of it per reference. */
const trailingRun = /\S*/y;

/**
 * Every reference-shaped word of `body`, in the order it holds them: the references one reading
 * of that body found (`readTextReferences` - a `dispatch://` reference, a dashboard address, an
 * issue key written bare, a `#id`) and the GitHub issue and pull-request URLs it leaves alone,
 * which Dispatch knows nothing of. The reading is the caller's, so a body is read once however
 * many times its words are walked. A word spans only what its reference spans: the sentence
 * punctuation and emphasis the reader trims off a reference stays outside it.
 */
function referenceWords(body: string, references: readonly TextReference[]): ReferenceWord[] {
  const words: ReferenceWord[] = references.map((reference) => ({
    end: reference.end,
    reference,
    start: reference.start,
  }));
  // Every URL span, `http://` and `https://` alike (a span that is no `dispatch://` one starts
  // with `http`), is read by the web app's one reading of a GitHub address, so a plain `http://`
  // address and a host in another case card as the issue page reads them. The card asks
  // GitHub's issues endpoint, which answers for a pull request too.
  for (const span of referenceSpans(body, "http")) {
    const address = parseGitHubAddress(span.value);
    if (address !== undefined) {
      words.push({
        end: span.start + span.value.length,
        github: {
          href: span.value,
          path: `/repos/${address.owner}/${address.name}/issues/${address.number}`,
        },
        start: span.start,
      });
    }
  }
  words.sort((one, other) => one.start - other.start);
  return words;
}

/**
 * How much of what trails the reference at `word` belongs to the word that holds it: the
 * non-whitespace run after it, when the reference grammar's own trim would cut all of that run
 * back to the reference (`trimReference`: a stop, a comma, the `*`, `_` and `~` that close
 * emphasis, an unopened parenthesis). `undefined` where it would leave any of it, which is a
 * word holding something besides its reference. The one list of those characters is
 * `trimReference`'s; this asks it rather than keeping a copy.
 */
function trimmedTail(body: string, word: ReferenceWord): string | undefined {
  trailingRun.lastIndex = word.end;
  const tail = trailingRun.exec(body)?.[0] ?? "";
  if (tail === "") {
    return "";
  }
  const written = body.slice(word.start, word.end);
  return trimReference(written + tail) === written ? tail : undefined;
}

/**
 * The one word of `body` where `body` is one reference and nothing else, else `undefined`. A
 * body that is one reference and nothing else shows a card; a body of two or more references,
 * or words beside a reference, shows none, and its references draw inline, as prose does, so a
 * short note of references never becomes a column of cards. The words are read from the text
 * alone, so a body of more than one reference starts none of the reads a card would need.
 *
 * On either side of the word there is only whitespace, and the word may end in what the
 * reference grammar trims off a reference in prose (`trimmedTail`), so a body of one reference
 * and a full stop is still that reference; anything else it holds - prose, the `**` of emphasis
 * opened before it, a bracket - leaves a character the word does not cover, which is this
 * answering `undefined`.
 *
 * Two references run together with no whitespace between them (`dispatch://A` and a URL) are
 * one run to the span reader, which names nothing, so such a body shows no card: a word is one
 * reference or none.
 */
function soleReference(body: string, words: readonly ReferenceWord[]): ReferenceWord | undefined {
  const [word] = words;
  if (word === undefined || words.length !== 1 || !whitespaceOnly.test(body.slice(0, word.start))) {
    return undefined;
  }
  const tail = trimmedTail(body, word);
  return tail !== undefined && whitespaceOnly.test(body.slice(word.end + tail.length))
    ? word
    : undefined;
}

/**
 * The card `body` shows, or `undefined` for a body that shows none: it is one reference and
 * nothing else (`soleReference`), and that reference is a GitHub issue or pull request, or
 * names a page of this dashboard, which is `references`, the reading made once the queries
 * answered. A key whose issue does not exist, a `#id` no question of the body's document
 * declares, and an id prefix nothing resolved each name nothing, and show no card - until they
 * resolve, and for good where they never do. So do the two a card could only lie about: a
 * reference a code context holds, which is the author's own text and no link anywhere
 * (`TextReference.inCode`), and one with no page to open - a person, whom nothing shows (R5).
 */
function referenceCard(
  body: string,
  references: readonly TextReference[]
): ReferenceCard | undefined {
  const word = soleReference(body, referenceWords(body, references));
  if (word === undefined) {
    return undefined;
  }
  if (word.github !== undefined) {
    return { github: word.github };
  }
  const found = word.reference;
  if (found === undefined || found.unresolved || found.route === undefined || found.inCode) {
    return undefined;
  }
  // The gate every href of a typed reference goes through, asked here so the body shows no
  // card it could not link: the card's own href is the same reading, with the issue summary
  // a pinned block of a spec waits on (`useReferenceHref`).
  if (referenceHref(found.route) === undefined) {
    return undefined;
  }
  return {
    dispatch: {
      reference: buildDispatchReference(found.route),
      route: found.route,
      text: found.text,
    },
  };
}

/**
 * The card under a body that is one reference and nothing else, for a caller that has already
 * read that body, in the margin, the Inbox thread and the Conversation alike. The predicate is
 * one (`referenceCard`), over the one reader of what a text cites (`text-references.ts`), so
 * every form a reference is written in counts the same - a `dispatch://` reference, a dashboard
 * address, an issue key on its own, and a `#` and the id of a question block of the body's
 * source - and a GitHub issue or pull-request URL, which Dispatch does not read, counts too.
 *
 * A reference may end its sentence: a word is still one reference when everything it holds
 * beyond it is what the reference grammar itself trims (`trimmedTail`), so `dispatch://CORE-1.`
 * and `CORE-1,` card as they always have. A body with anything else beside its reference shows
 * none, a second reference included: `MarkdownBody` already draws each reference inline, so a
 * card there would say the same thing twice. A word that names nothing shows none either, so a
 * body of one bare key whose issue does not exist stays the text it is.
 *
 * Both readings are the caller's (`useTextReferences`): `written`, the text alone, which the
 * shape is read from, and `reading`, the same text with everything the queries answered, which
 * the card is. The renderer that mounts this has made both for the body it painted, so a body
 * costs one reading however many readers of it there are.
 */
export function UnfurlRead({
  body,
  bodyRoot,
  reading,
  written,
}: {
  body: string;
  bodyRoot?: RefObject<HTMLElement | null>;
  /** The body's references with every fact its queries answered: what the card is. */
  reading: TextReading;
  /** The row of the reading list the card is drawn on (`UnfurlProps`). */
  surface?: DispatchReadingSurface;
  /** The body's references as the text alone reads: what its shape is read from. */
  written: TextReading;
}): ReactNode {
  const held = useContext(ReferenceReadsHeld);
  const shaped = useMemo(
    () => soleReference(body, referenceWords(body, written.references)) !== undefined,
    [body, written]
  );
  const card = useMemo(
    () => (shaped && !held ? referenceCard(body, reading.references) : undefined),
    [body, held, reading, shaped]
  );

  if (card === undefined) {
    return null;
  }
  if (card.dispatch === undefined) {
    return <GitHubUnfurl href={card.github.href} path={card.github.path} bodyRoot={bodyRoot} />;
  }
  return (
    <section aria-label="References" className="mt-3 space-y-2">
      <DispatchUnfurl card={card.dispatch} />
    </section>
  );
}

/**
 * `UnfurlRead` for a caller that has read nothing: it makes both readings itself.
 *
 * Only a body already shaped like a card asks the server anything: the shape is read first,
 * from the text alone, and the queries behind the key, the `#id` or the id prefix
 * (`useTextReferences`) are started only for a body that passed it. Almost every body is prose
 * and starts none. The rendered body mounts `UnfurlRead` with its own readings instead
 * (`MarkdownBody`), having started those queries for the links in the text itself. `body` is a
 * whole stored text, so both readings read it as one (`TextExtent.wholeText`).
 */
export function Unfurl({ body, source, surface }: UnfurlProps): ReactNode {
  const origins = dispatchOrigins();
  const written = useMemo(
    () => readTextReferences(body, { origins }, { wholeText: true }),
    [body, origins]
  );
  const shaped = useMemo(
    () => soleReference(body, referenceWords(body, written.references)) !== undefined,
    [body, written]
  );
  const { reading } = useTextReferences(shaped ? body : "", source, { wholeText: true });
  return <UnfurlRead body={body} reading={reading} surface={surface} written={written} />;
}
