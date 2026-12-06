import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
import { Link, Navigate, useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { pageOutlineColumn } from "../../../theme/classes";
import {
  primaryButtonBg,
  primaryButtonHoverBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../../theme/shell-classes";
import { ItemMatchList } from "../../issue/ItemMatchList";
import type { ItemLanding, ItemRoute } from "../../issue/useItemLanding";
import {
  type AddressFallback,
  landingPath,
  namedBy,
  useAddressFallback,
  useAddressTarget,
} from "../address-target";
import { useCurrentPoint } from "../current-point";
import { useOutlineEditing } from "../IssuePresetPanels";
import { IssueTree } from "../IssueTree";
import { type IssueAddress, issueAddress, presetPath } from "../issue-address";
import { artifactsBySlug } from "../issue-artifacts";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { KEY_REPORTS } from "../page-structure";
import { ADDRESS_FALLBACK_WORDS, EMPTY_STATE_LINES } from "../page-words";
import { presetView } from "../presets";
import { abortOnReaderAct, startedFor } from "../reader-acts";
import type { SlotProps } from "../slot-props";
import { statementNumbers } from "../spec-filter/spec-index";
import { specSummary } from "../spec-summary";
import { focusIsLoose } from "../tree-focus";
import { pathTo } from "../tree-fold";
import { nodesInOrder } from "../tree-keys";
import { FailedReadLine } from "./failed-read-line";
import { useFirstFrame } from "./first-frame";
import { useFollowing } from "./following";

/** Filled by INFRA-1196 part G, "A node's row", then part I, "The outline". */
export function BodySlot({ acts: given, issue, route }: BodySlotProps): ReactNode {
  // The outline: the issue's one tree as the Conversation view leaves it, every level drawn, in
  // place of the rows drawn with every branch open before it. The spec's summary callout is no
  // row of it: the Spec view draws it as the issue's three sentences.
  const { hash, search, state } = useLocation();
  const following = useFollowing();
  const specSlug = primarySpec(issue)?.slug;
  const address = issueAddress(route, search, hash, specSlug);
  // The tree, and whether every read its nodes come from holds its answer (`useOutlineReads`).
  // Until then a tree with no node is one whose nodes have not arrived, and the outline's line
  // that the issue holds nothing would be false on every cold load, so the outline draws nothing
  // in its place; so would `q` and `w` saying there is no question or decision to go to, so they
  // say nothing. A read that stands failed holds nothing either, and the outline says so over
  // its rows (`failed`). Under a words filter the line that nothing holds the words waits on the
  // names as well (`namesHeld`): a plan task's or a callout's words come from them alone, so
  // before they are held such a node matches nothing, and the outline draws nothing in the
  // line's place. With no filter on the line reads no words, and does not wait on the names.
  // What the page publishes of its batched names read the tree hands its rows and crumbs in the
  // render that draws them (`published`), so none of them reads a reference the page asks for.
  const { failed, namesHeld, published, reads, readsHeld, readsSettled, root } =
    useOutlineReads(issue);
  const key = issue.key;
  // The conversation's current point (R12), read from the whole tree so a filter does not move it.
  const point = useCurrentPoint(root);
  // Each statement of the issue by its address, with its number, read from the whole tree so a
  // filter numbers none of them again, which a row's line of other parents names it by.
  const numbers = useMemo(() => {
    const byId = statementNumbers(root);
    return new Map(
      nodesInOrder(root).flatMap((node): [string, number][] => {
        const number = byId.get(node.id);
        return number === undefined || node.reference === undefined
          ? []
          : [[node.reference, number]];
      })
    );
  }, [root]);
  // The address's own node is resolved against the whole tree and then kept by the view, so an
  // address that names a node the words filter would not have matched still draws it. An item
  // the tree holds no node of falls back to the item's own page once the reads are held, unless
  // the tree has held it since the address was followed (`useAddressFallback`); a turn the
  // outline leaves out lands on its nearest drawn ancestor, which the view keeps as it keeps the
  // address's own node; and a block or the children the tree holds no node of are said to be
  // so, in the outline's place.
  const addressed = useAddressTarget(root, address);
  // The row the reader had on this entry of their history, which a choice of a Contents entry
  // recorded on it as it left it, and on the entry it wrote (`slots/contents.tsx`): coming back to
  // the entry, by Back or Forward, lands on that row before the node the address names, where the
  // whole tree holds it, and the view keeps it as it keeps the address's own node. A reader who
  // had the page's very top there is given the top back, the focus on that row (`readerTop`).
  // It is read as each view with an index reads it (`recordedRowOf`).
  const record = recordedRowOf(state);
  const readerRow = record?.readerRow;
  const recorded = useMemo(
    () => (readerRow === undefined ? undefined : pathTo(root, readerRow)),
    [readerRow, root]
  );
  const fallback = useAddressFallback({
    address,
    issue,
    reads,
    readsHeld,
    reveal: addressed.reveal,
    root,
    route,
    search,
  });
  const ancestor = fallback?.kind === "agents-only" ? fallback.ancestor : undefined;
  const ancestorNamed = useMemo(
    () => (ancestor === undefined ? undefined : namedBy(ancestor)),
    [ancestor]
  );
  const addressNamed = ancestorNamed ?? addressed.named;
  const recordedId = recorded?.at(-1)?.id;
  const named = useMemo(
    () =>
      recordedId === undefined || addressNamed.has(recordedId)
        ? addressNamed
        : new Set([...addressNamed, recordedId]),
    [addressNamed, recordedId]
  );
  const memo = useMemo(() => specSummary(root, specSlug ?? "")?.id, [root, specSlug]);
  // The rows are drawn at the page's first frame (`useFirstFrame`), the frame the view row draws
  // its controls in, so no view of the tree is made before it, which would be drawn by no one.
  const firstFrame = useFirstFrame();
  const view = useMemo(
    () => (firstFrame ? presetView(root, "conversation", address.filter, named, memo) : undefined),
    [address.filter, firstFrame, memo, named, root]
  );
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const request = useOutlineRequest();
  // Whether the reader has acted since they followed the address, after which the address's row
  // drawn after the act does nothing to the page (`IssueTree`'s `addressActs`).
  const own = useRef<AbortController | undefined>(undefined);
  const acts = given ?? own;
  // Whether the focus is on the body's box - a row of the outline, or a line drawn in its place -
  // as it stays while those swap (`useFocusHeld`).
  const { box, held } = useFocusHeld();
  // Whether a line drawn in the outline's place takes the focus (`useFocusOnDraw`): always while
  // the reader has not acted since they followed the address, and after an act only where the
  // focus was on the body's box and nothing holds it as the line is drawn - it fell to the page's
  // body with what the line replaces. The mark stays set where the focus fell to the body with no
  // focusout leaving the box - a row the page took out while the outline stayed - and a control
  // outside the box the reader pressed after that holds the focus, which it keeps.
  const takesFocus = useCallback(
    (drawn: HTMLElement) =>
      acts.current?.signal.aborted !== true || (held.current && focusIsLoose(drawn)),
    [acts, held]
  );
  // The document a row of the outline is being edited in, and that document's one editor, which
  // the body draws for the row to take onto its own stage (`useOutlineEditing`).
  const { onEditing, panels } = useOutlineEditing(issue);
  const isClosed = issue.closed_at !== null;
  return (
    <NoTooltips>
      {given === undefined && <ReaderActsWatch into={own} key={following} />}
      {/* The outline's measure (`pageOutlineColumn`): the width every view draws its content
          at. Beside the Contents pane the column is narrower than that by the pane, and the
          outline takes the whole of it, so its right edge stands where every view's does. On a
          phone 4 px from the left edge and 10 px from the right, as the prototype's `#reading`
          is there, so the bullets keep the picture's place. Its `data-issue-body` is the body's
          own mark, which tells it from a view drawn in its place (`StageSlot`): a view draws a
          tree named as the outline is. Its rows are drawn at the page's first frame
          (`useFirstFrame`), the frame the view row draws its controls in. */}
      <div className={pageOutlineColumn} data-issue-body="" ref={box}>
        {view === undefined ? null : fallback?.kind === "landing" ? (
          // Keyed on the following, so a link to the same item followed again is drawn anew and
          // takes the focus again.
          <ItemFallback fallback={fallback} key={following} takesFocus={takesFocus} />
        ) : fallback?.kind === "absent" ? (
          // Keyed on the following, as the item's own page is.
          <NotFoundLine
            {...ADDRESS_FALLBACK_WORDS[fallback.target.kind]}
            issueKey={key}
            key={following}
            takesFocus={takesFocus}
          />
        ) : (
          <IssueTree
            addressActs={acts}
            addressKey={following}
            artifacts={artifacts}
            context={view.context}
            emptyLine={
              address.filter === ""
                ? EMPTY_STATE_LINES.conversation
                : namesHeld
                  ? EMPTY_STATE_LINES.no_match
                  : undefined
            }
            failedReads={failed}
            focusReveal
            // The words filter's Escape comes before the outline is left.
            holdsEscape={address.filter !== ""}
            isClosed={isClosed}
            {...(ancestor === undefined || recorded !== undefined
              ? {}
              : { landingReport: KEY_REPORTS.agents_thread })}
            onEditing={onEditing}
            point={point}
            published={published}
            readsHeld={readsHeld}
            readsSettled={readsSettled}
            {...(request === undefined ? {} : { request })}
            reveal={recorded ?? ancestor ?? addressed.reveal}
            revealAtTop={recorded !== undefined && record?.readerTop === true}
            revealReadersRow={recorded !== undefined}
            root={view.root}
            rootRow={view.rootRow}
            statementNumbers={numbers}
          />
        )}
      </div>
      {panels}
    </NoTooltips>
  );
}

/** What a choice of a Contents entry or a press of a line of a view's index records on an entry
 *  of the reader's history, beside what the entry's state already holds (`slots/contents.tsx`):
 *  the node id of the row the reader had there, which the outline (`BodySlot`) and each view with
 *  an index (`spec-filter/address-landing.ts`'s `useAddressLanding`) land on when the reader comes
 *  back to the entry, and whether they had the page's very top there, scrolled 0 px, which is
 *  then theirs and not the row's place: the landing gives the top back and focuses the row where
 *  it stands. */
export interface ReaderRow {
  readonly readerRow: string;
  readonly readerTop?: boolean;
}

/** The row the history state `state` records the reader had (`ReaderRow`), or undefined where it
 *  records none. */
export function readerRowOf(state: unknown): string | undefined {
  return typeof state === "object" &&
    state !== null &&
    "readerRow" in state &&
    typeof state.readerRow === "string"
    ? state.readerRow
    : undefined;
}

/** What the history state `state` records of the row the reader had (`ReaderRow`): the row, and
 *  whether they had the page's very top there; undefined where it records no row. The one reader
 *  of the record, which the outline and each view with an index read it by. */
export function recordedRowOf(state: unknown): ReaderRow | undefined {
  const readerRow = readerRowOf(state);
  return readerRow === undefined ? undefined : { readerRow, readerTop: readerTopOf(state) };
}

/** What a view with an index reads of the address the reader is at, for `issue` and `route`: what
 *  the address opens (`issueAddress`), and the row the entry of the reader's history records they
 *  had there (`recordedRowOf`), which the view lands on, where it draws it, before what the
 *  address names: Back from a press of a line of the view's index or of a Contents entry. */
export function useViewAddress({ issue, route }: SlotProps): {
  readonly address: IssueAddress;
  readonly readerRow: ReaderRow | undefined;
} {
  const { hash, search, state } = useLocation();
  return {
    address: issueAddress(route, search, hash, primarySpec(issue)?.slug),
    readerRow: recordedRowOf(state),
  };
}

/** Whether the history state `state` records that the reader had the page's very top
 *  (`ReaderRow`'s `readerTop`). */
function readerTopOf(state: unknown): boolean {
  return (
    typeof state === "object" && state !== null && "readerTop" in state && state.readerTop === true
  );
}

/**
 * Starts the controller the reader's first act since the address was followed aborts
 * (`READER_ACTS`), and puts it in `into`: one for each following, as the body keys this on the
 * following (`useFollowing`) where it is handed no controller's ref - drawn by the stage in a
 * view's place where the focus was the view's (`StageSlot`), or bare in the outline's own tests -
 * and the stage keys its own so. It draws nothing. It is
 * started in a layout effect, which runs before every passive effect of that commit, and every
 * reader of the controller reads it in a passive effect (`IssueTree.tsx`'s effect that reads
 * `addressActs`, `useFocusOnDraw`'s that calls `takesFocus`): a line drawn in the commit of the
 * following itself reads the following's own controller.
 */
export function ReaderActsWatch({ into }: { into: ReaderActs }): ReactNode {
  const following = useFollowing();
  useLayoutEffect(() => {
    const watched = abortOnReaderAct();
    startedFor(watched, following);
    into.current = watched;
    return () => watched.abort();
  }, [following, into]);
  return null;
}

/**
 * Whether the focus is on the body's box (`box`, given to it as its ref), which stays as the
 * outline and every line drawn in its place swap: what a line drawn in the outline's place reads
 * to take the focus the element it replaces took off the page with it (`BodySlot`'s `takesFocus`).
 *
 * It is read by listeners of the page's own on the box, which hear every focus inside its DOM,
 * an element a React portal draws there included - the document a row is being edited in, whose
 * React parent is the body's `panels`, beside the box - where React's `onFocus` and `onBlur` on
 * the box hear only what React draws inside it. The focus going into the box marks it held. The
 * focus leaving it - for an element outside it, or for none, as Tab out of the outline, the
 * page's last tab stop, or a press on blank space leaves it - clears the mark, unless the element
 * it left has left the page: Chromium fires blur and focusout, its relatedTarget null, at a
 * focused element React takes out of the page, while that element is still connected (measured
 * in Chromium 156), so the mark is cleared a microtask later, and only where that element is
 * still connected and the focus has not come back into the box. React commits synchronously, so
 * an element it took out is detached by then, and the line drawn in its place takes the focus.
 * The listeners are added in a layout effect, before the passive effect that focuses a line
 * drawn in the same commit (`useFocusOnDraw`), which they hear.
 */
function useFocusHeld(): { box: RefObject<HTMLDivElement | null>; held: FocusHeld } {
  const box = useRef<HTMLDivElement | null>(null);
  const held = useRef(false);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    const listening = new AbortController();
    element.addEventListener(
      "focusin",
      () => {
        held.current = true;
      },
      { signal: listening.signal }
    );
    element.addEventListener(
      "focusout",
      (event) => {
        const to = event.relatedTarget;
        if (to instanceof Node && element.contains(to)) return;
        const left = event.target;
        queueMicrotask(() => {
          if (left instanceof Node && left.isConnected) {
            held.current = element.contains(document.activeElement);
          }
        });
      },
      { signal: listening.signal }
    );
    return () => listening.abort();
  }, []);
  return { box, held };
}

/**
 * The address's item's own page, drawn in the outline's place where the tree holds no node of
 * the item and the old page's landing has read it (`useAddressFallback`), as today's page draws
 * it (`issue/IssuePage.tsx`, `IssueDetail`): an item of another issue, or one beside a document,
 * is gone to, and so is the whole id an id written short names; the several items a short id
 * names are listed to choose from; and an item the issue holds none of, or whose read failed,
 * is said to be so. The list and the failure take the focus as they are drawn, so it is on the
 * line that names the item and never left on the page's body, unless the reader has acted since
 * the address was followed: the focus is then where they put it, nowhere included - a press on
 * blank space. A line drawn in place of what held the focus on the body's box takes it while
 * nothing else holds it, as the focus fell to the page's body with what it was on, which is no
 * place the reader put it: a row of the outline the reader had moved to, the outline replaced as
 * the item's read answered, or a Retry pressed, and its read answering that the item is gone, or
 * naming several. `takesFocus` says which (`BodySlot`).
 *
 * Going to a document goes to the address that opens it with the item marked (`landingPath`),
 * never to the one the old landing writes (`?comment=`), which this page reads as the item's
 * node again and would go to the same document again and again.
 */
function ItemFallback({
  fallback,
  takesFocus,
}: {
  fallback: Extract<AddressFallback, { kind: "landing" }>;
  takesFocus: TakesFocus;
}): ReactNode {
  const { failure, landing, retrying, route } = fallback;
  // The address is replaced rather than added to the reader's history, so Back still leaves the
  // page they came from.
  if (landing.kind === "redirect" || landing.kind === "rewrite") {
    return <Navigate replace to={landingPath(landing.to)} />;
  }
  if (landing.kind === "ambiguous") {
    return <MatchList candidates={landing.candidates} route={route} takesFocus={takesFocus} />;
  }
  const words = ADDRESS_FALLBACK_WORDS.items[route.kind];
  if (landing.kind === "missing") {
    return <NotFoundLine {...words.missing} issueKey={route.key} takesFocus={takesFocus} />;
  }
  return (
    <ItemReadFailed
      {...words.unreadable}
      failure={failure}
      onRetry={landing.retry}
      retrying={retrying}
      takesFocus={takesFocus}
    />
  );
}

/** The several items an id written short names, to choose from (`ambiguous`), which take the
 *  focus as they are drawn (`useFocusOnDraw`). */
function MatchList({
  candidates,
  route,
  takesFocus,
}: {
  candidates: Extract<ItemLanding, { kind: "ambiguous" }>["candidates"];
  route: ItemRoute;
  takesFocus: TakesFocus;
}): ReactNode {
  const list = useFocusOnDraw<HTMLDivElement>(takesFocus);
  return (
    <div ref={list} tabIndex={-1}>
      <ItemMatchList candidates={candidates} route={route} />
    </div>
  );
}

/** What the reader's first act since the address was followed aborts (`ReaderActsWatch`). */
type ReaderActs = RefObject<AbortController | undefined>;

/** The body's props: the slot's own, and the reader's acts since the address was followed, which
 *  the stage watches and hands the body it draws (`acts`). Left out, the body watches its own from
 *  its first draw: the stage leaves it out where it draws the body in a view's place while the
 *  focus was the view's (`StageSlot`), and the outline's own tests draw the body bare. */
type BodySlotProps = SlotProps & { readonly acts?: ReaderActs };

/** Whether the focus is on the body's box, or was as the element holding it there left the
 *  page (`BodySlot`'s `held`). */
type FocusHeld = RefObject<boolean>;

/** Whether an element drawn in the outline's place, `drawn`, takes the focus as it is drawn
 *  (`BodySlot`'s `takesFocus`). */
type TakesFocus = (drawn: HTMLElement) => boolean;

/**
 * The element its ref is given to takes the focus once it is drawn where `takesFocus` says it
 * does: while the reader has not acted since the address was followed, as the landing on a row
 * does (`IssueTree.tsx`), or where the focus was on the body's box and nothing else holds it as
 * the element is drawn, since what it is drawn in place of took the focus off the page with it -
 * a row of the outline the reader had moved to, or a Retry they pressed, whose read then
 * answered. Anywhere else the focus is the reader's after such an act, nowhere included: a line
 * drawn after they pressed blank space, or Tab from the outline to the page's body, takes none,
 * as the row takes none, and one drawn after they pressed a control outside the box leaves the
 * focus on that control.
 */
function useFocusOnDraw<T extends HTMLElement>(takesFocus: TakesFocus) {
  const element = useRef<T>(null);
  useEffect(() => {
    const drawn = element.current;
    if (drawn !== null && takesFocus(drawn)) drawn.focus();
  }, [takesFocus]);
  return element;
}

/**
 * What an address names that this issue's page does not hold - an item the issue holds none of,
 * a block no node carries, the children of an issue with none - said where the outline would
 * be, with the focus on its heading (`useFocusOnDraw`) and a way back to the outline of the
 * issue, Conversation's own address (`presetPath`, dispatch://INFRA-5702/spec#b-r-new-page).
 *
 * A copy of the missing line of `issue/IssuePage.tsx`'s `ItemLandingFailure`, which that file
 * keeps to itself, as `IssueOutlinePage.tsx` copies today's failed states: today's page is
 * changed by additions alone, and the copy goes when that page is removed. Its words are
 * `ADDRESS_FALLBACK_WORDS`: `heading`, and `line`, cut where the issue's key goes. It is drawn
 * as the shell's `NotFoundPage` draws its line, but here: that page names the whole window "Not
 * found", where the issue's page stands around it. The heading is the page's second level, under
 * the issue's.
 */
function NotFoundLine({
  heading,
  issueKey,
  line,
  takesFocus,
}: {
  heading: string;
  issueKey: string;
  line: { readonly after: string; readonly before: string };
  takesFocus: TakesFocus;
}): ReactNode {
  const title = useFocusOnDraw<HTMLHeadingElement>(takesFocus);
  return (
    <section>
      <h2 className="mb-2 text-2xl font-semibold" ref={title} tabIndex={-1}>
        {heading}
      </h2>
      <p className={textSecondaryOnCanvas}>{`${line.before}${issueKey}${line.after}`}</p>
      <Link
        className={`mt-4 inline-block rounded-lg px-3 py-2 text-sm font-medium ${primaryButtonBg} ${primaryButtonHoverBg}`}
        to={presetPath(issueKey, "conversation")}
      >
        {`${ADDRESS_FALLBACK_WORDS.back.before}${issueKey}${ADDRESS_FALLBACK_WORDS.back.after}`}
      </Link>
    </section>
  );
}

/**
 * An address's item whose read failed (`unavailable`), named in the page, where the outline
 * would be, with the focus on its heading, as `issue/IssuePage.tsx`'s `ItemLandingFailure` names
 * it, in its words (`ADDRESS_FALLBACK_WORDS`): `heading`, and `message`, its alert's. Its Retry
 * is the new page's failed read's line (`FailedReadLine`): busy while the read runs again
 * (`retrying`) and never disabled, and each failure (`failure`, the failures since the address
 * was followed) draws its alert afresh, so a screen reader says a second failure again.
 */
function ItemReadFailed({
  failure,
  heading,
  message,
  onRetry,
  retrying,
  takesFocus,
}: {
  failure: number;
  heading: string;
  message: string;
  onRetry: () => void;
  retrying: boolean;
  takesFocus: TakesFocus;
}): ReactNode {
  const title = useFocusOnDraw<HTMLHeadingElement>(takesFocus);
  return (
    <section>
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} ref={title} tabIndex={-1}>
        {heading}
      </h2>
      <div className="mt-2">
        <FailedReadLine failure={failure} message={message} onRetry={onRetry} retrying={retrying} />
      </div>
    </section>
  );
}
