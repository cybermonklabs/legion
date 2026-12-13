import { type ReactNode, type RefObject, useCallback, useEffect, useMemo, useRef } from "react";
import { Link, Navigate, useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { useDelayedFocus } from "../../../components/reader-acts";
import { useLeavingWatch } from "../../../hooks/useFocusHandOff";
import {
  primaryButtonBg,
  primaryButtonHoverBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../../theme/shell-classes";
import { ItemMatchList } from "../../issue/ItemMatchList";
import type { ItemLanding, ItemRoute } from "../../issue/useItemLanding";
import { buildIssuePath } from "../../refs/page-routes";
import { focusIsLoose } from "../../shell/roving";
import { useMediaQuery } from "../../shell/useDialog";
import {
  type AddressFallback,
  landingPath,
  namedBy,
  useAddressFallback,
  useAddressTarget,
} from "../address-target";
import { useBodyFrame } from "../body-frame/BodyFrame";
import { CONTENTS_PANE_QUERY } from "../contents-frame";
import { useCurrentPoint } from "../current-point";
import { GraphViewBody } from "../graph-view/GraphViewBody";
import { useOutlineEditing } from "../IssuePresetPanels";
import { IssueTree } from "../IssueTree";
import { issueAddress, presetPath } from "../issue-address";
import { artifactsBySlug } from "../issue-artifacts";
import { NoTooltips } from "../NoTooltips";
import { usePageOutline } from "../outline/CanonicalOutlineProvider";
import { ChildrenSection } from "../outline/ChildrenSection";
import type { CanonicalOutline } from "../outline/outline-client";
import { useOutlineReads } from "../outline-reads";
import { useOutlineRequest } from "../outline-request";
import { KEY_REPORTS } from "../page-structure";
import { ADDRESS_FALLBACK_WORDS, EMPTY_STATE_LINES } from "../page-words";
import { presetView } from "../presets";
import { ContinuedRedirect, useFollowingReaderActs } from "../reader-acts";
import type { SlotProps } from "../slot-props";
import { specSummary } from "../spec-summary";
import { reachPart } from "../useIssueKeymap";
import { CanonicalOutlineControls, useCanonicalTarget } from "./canonical-outline";
import { InShortSlot } from "./contents";
import { FailedReadLine } from "./failed-read-line";
import { useFollowing } from "./following";

export function BodySlot(
  props: SlotProps & {
    /** A tree read's Retry hand-off across the standalone view's replacement, not permission
     *  for the independent read an unresolved target may need (`useAddressFallback`). */
    readonly retryActs?: RefObject<AbortController | undefined>;
  }
): ReactNode {
  const page = usePageOutline();
  return page === undefined ? (
    <StandaloneBodySlot {...props} />
  ) : (
    <CanonicalBodySlot issue={props.issue} outline={page.outline} route={props.route} />
  );
}

function CanonicalBodySlot({
  issue,
  outline,
  route,
}: SlotProps & { readonly outline: CanonicalOutline }): ReactNode {
  const acts = useFollowingReaderActs();
  const { width } = useBodyFrame();
  const reveal = useCanonicalTarget(issue, route, outline);
  const reread = useCallback(() => void outline.invalidate(), [outline]);
  return (
    <NoTooltips>
      <div className="mx-auto flex w-full max-w-[1000px] min-w-0 flex-col" data-issue-body="">
        {(issue.children?.length ?? 0) === 0 ? null : (
          <ChildrenSection childIssues={issue.children ?? []} />
        )}
        <GraphViewBody
          addressActs={acts}
          addressedNodeId={reveal}
          allocatedFrameWidthPx={width}
          issueKey={issue.key}
          isClosed={issue.closed_at !== null}
          nodeEditorTransport={undefined}
          onSettled={reread}
          ownerMode="document"
          source={outline.source}
          view="conversation"
        />
        <CanonicalOutlineControls outline={outline} />
      </div>
    </NoTooltips>
  );
}

function StandaloneBodySlot({
  issue,
  retryActs,
  route,
}: SlotProps & {
  readonly retryActs?: RefObject<AbortController | undefined>;
}): ReactNode {
  // The outline: the issue's one tree as the Conversation view leaves it, folded to the
  // frontier, in place of the rows drawn with every branch open before it. The spec's summary
  // callout is no row of it: its three sentences stand on the memo's surface, in the Contents
  // pane from 1024 px up and above the outline below that (`InShortSlot`), and the children's
  // section stands above the outline where the issue has children (`ChildrenSection`).
  const { hash, search } = useLocation();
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
  // The address's own node is resolved against the whole tree and then kept by the view, so an
  // address that names a node the words filter would not have matched still draws it. An item
  // the tree holds no node of falls back to the item's own page once the reads are held, unless
  // the tree has held it since the address was followed (`useAddressFallback`); a turn the
  // outline leaves out lands on its nearest drawn ancestor, which the view keeps as it keeps the
  // address's own node; and a block or the children the tree holds no node of are said to be
  // so, in the outline's place.
  const addressed = useAddressTarget(root, address);
  const fallback = useAddressFallback({
    address,
    issue,
    reads,
    readsHeld,
    reveal: addressed.reveal,
    root,
    route,
    search,
    treeRetry: retryActs?.current,
  });
  const ancestor = fallback?.kind === "agents-only" ? fallback.ancestor : undefined;
  const ancestorNamed = useMemo(
    () => (ancestor === undefined ? undefined : namedBy(ancestor)),
    [ancestor]
  );
  const named = ancestorNamed ?? addressed.named;
  const memo = useMemo(() => specSummary(root, specSlug ?? "")?.id, [root, specSlug]);
  const view = useMemo(
    () => presetView(root, "conversation", address.filter, named, memo),
    [address.filter, memo, named, root]
  );
  const artifacts = useMemo(() => artifactsBySlug(issue), [issue]);
  const request = useOutlineRequest();
  // Whether the reader has acted since they followed the address, after which the address's row
  // drawn after the act does nothing to the page (`IssueTree`'s `addressActs`). A tree read's Retry
  // may own its answer's landing instead, until an independent target read ends that hand-off.
  const followingActs = useFollowingReaderActs();
  const acts = retryActs?.current === undefined ? followingActs : retryActs;
  // A press of the Retry of an item's failed read (`ItemReadFailed`) reads the item again, and
  // the line its read answers with - the item gone, or the several items a short id names - is
  // drawn in place of the failure, Retry with it, so the focus Retry held falls to the page's
  // body: a loss the reader's own press caused, which that line answers by taking the focus while
  // the reader has not moved the focus out of the body's box (`box`), or pressed outside it, since
  // the press (`retried`, `useLeavingWatch`). The press is owed a line until a line takes the
  // focus (`takesFocus`), the read answers with no line drawn in the failure's place, or the watch
  // fires.
  const box = useRef<HTMLDivElement>(null);
  const retried = useLeavingWatch();
  const retry = useCallback(
    (again: () => void) => {
      retried.start(true, (node) => box.current?.contains(node) === true);
      again();
    },
    [retried]
  );
  // The read a Retry sent has answered. A line drawn in the failure's place took the focus in
  // that commit, as a child's effect runs before its parent's; a read that failed again leaves
  // the failure drawn, with the focus on its Retry, and the press is owed nothing more.
  const retrying = fallback?.kind === "landing" && fallback.retrying;
  useEffect(() => {
    if (!retrying) retried.take();
  }, [retried, retrying]);
  // Whether a line drawn in the outline's place takes the focus (`useFocusOnDraw`): always while
  // the reader has not acted since they followed the address, as the address's row does, and
  // after an act only where the reader's own Retry took the focus off the page with the failure
  // the line replaces, and nothing holds the focus as the line is drawn. A loss the reader did not
  // cause - a row of the outline they moved to, taken out by a read, or the outline replaced as
  // the item's read answered - leaves the focus on the page's body, as `components/focus-place.ts`
  // states, and so does a focus the reader left there.
  const takesFocus = useCallback(
    (drawn: HTMLElement) => {
      if (acts.current?.signal.aborted !== true) return true;
      if (retried.held() === undefined || !focusIsLoose(drawn)) return false;
      retried.take();
      return true;
    },
    [acts, retried]
  );
  // The document a row of the outline is being edited in, and that document's one editor, which
  // the body draws for the row to take onto its own stage (`useOutlineEditing`).
  const { onEditing, panels } = useOutlineEditing(issue);
  const isClosed = issue.closed_at !== null;
  // Below 1024 px no Contents pane stands beside the outline, so the issue's three sentences and
  // the two rows under them stand above it, where a phone's reader reads what the issue is
  // without a press (root R8, `InShortSlot`).
  const paned = useMediaQuery(CONTENTS_PANE_QUERY);
  // The children's section at the top of the body, where the issue has children (R17.22). The
  // children's address and `t h` move the focus to it (R17.26): the address as the section is
  // drawn for it, in the outline's stead, which lands on no row of its own for it; `t h` from
  // anywhere on the page, as a chord reaches its part (`reachPart`).
  const childIssues = issue.children ?? [];
  const childrenNamed = childIssues.length > 0 && address.target?.kind === "children";
  const navigate = useNavigate();
  const watchChildren = useDelayedFocus();
  const toChildren = useCallback(() => {
    const landing = watchChildren(
      (into) =>
        into instanceof Element &&
        (into.matches("main") || into.closest("[data-children-section]") !== null)
    );
    navigate(buildIssuePath({ key, kind: "children" }));
    requestAnimationFrame(() => reachPart("children", landing));
  }, [key, navigate, watchChildren]);
  return (
    <NoTooltips>
      {/* The outline's measure, the prototype's `#pane`: at most 1000 px, in the middle of the
          column. On a phone 4 px from the left edge and 10 px from the right, as the
          prototype's `#reading` is there, so the bullets keep the picture's place. Its
          `data-issue-body` is the body's own mark, which tells it from a view drawn in its place
          (`StageSlot`): a view draws a tree named as the outline is. */}
      <div
        className="mx-auto flex w-full max-w-[1000px] min-w-0 flex-col max-[761px]:-mr-1 max-[761px]:-ml-2.5 max-[761px]:w-auto"
        data-issue-body=""
        ref={box}
      >
        {fallback?.kind === "landing" ? (
          // Keyed on the following, so a link to the same item followed again is drawn anew and
          // takes the focus again.
          <ItemFallback fallback={fallback} key={following} retry={retry} takesFocus={takesFocus} />
        ) : fallback?.kind === "absent" ? (
          // Keyed on the following, as the item's own page is.
          <NotFoundLine
            {...ADDRESS_FALLBACK_WORDS[fallback.target.kind]}
            issueKey={key}
            key={following}
            takesFocus={takesFocus}
          />
        ) : (
          <>
            {paned ? null : <InShortSlot issue={issue} route={route} />}
            {childIssues.length === 0 ? null : (
              <ChildrenSection
                childIssues={childIssues}
                focusKey={following}
                {...(childrenNamed ? { takesFocus } : {})}
              />
            )}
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
              filtering={view.filtering}
              focusReveal
              // The words filter's Escape comes before the outline is left.
              holdsEscape={address.filter !== ""}
              isClosed={isClosed}
              {...(ancestor === undefined ? {} : { landingReport: KEY_REPORTS.agents_thread })}
              {...(childIssues.length === 0 ? {} : { onChildren: toChildren })}
              onEditing={onEditing}
              point={point}
              published={published}
              readsHeld={readsHeld}
              readsSettled={readsSettled}
              {...(request === undefined ? {} : { request })}
              reveal={childrenNamed ? undefined : (ancestor ?? addressed.reveal)}
              root={view.root}
              rootRow={view.rootRow}
            />
          </>
        )}
      </div>
      {panels}
    </NoTooltips>
  );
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
 * blank space. After an act a line takes the focus only where it is drawn in place of the
 * failure whose Retry the reader pressed, its read answering that the item is gone, or naming
 * several, and nothing else holds the focus. A line drawn in place of a row of the outline the
 * reader had moved to, or of the outline as the item's read answered, takes none: no act of the
 * reader's took that focus. `takesFocus` says which (`BodySlot`), and `retry` is what a press of
 * the failure's Retry calls, with the read it asks again.
 *
 * Going to a document goes to the address that opens it with the item marked (`landingPath`),
 * never to the one the old landing writes (`?comment=`), which this page reads as the item's
 * node again and would go to the same document again and again. Going to the issue that owns the
 * item goes on with the address's following (`ContinuedRedirect`).
 */
function ItemFallback({
  fallback,
  retry,
  takesFocus,
}: {
  fallback: Extract<AddressFallback, { kind: "landing" }>;
  retry: (again: () => void) => void;
  takesFocus: TakesFocus;
}): ReactNode {
  const { failure, landing, retrying, route } = fallback;
  // The address is replaced rather than added to the reader's history, so Back still leaves the
  // page they came from.
  if (landing.kind === "redirect" && landing.owner !== undefined) {
    return <ContinuedRedirect to={landingPath(landing.to)} />;
  }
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
      onRetry={() => retry(landing.retry)}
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

/** Whether an element drawn in the outline's place, `drawn`, takes the focus as it is drawn
 *  (`BodySlot`'s `takesFocus`). */
type TakesFocus = (drawn: HTMLElement) => boolean;

/**
 * The element its ref is given to takes the focus once it is drawn where `takesFocus` says it
 * does: while the reader has not acted since the address was followed, as the landing on a row
 * does (`IssueTree.tsx`), or where what it is drawn in place of took the focus off the page with
 * the reader's own Retry, and nothing else holds the focus as the element is drawn. Anywhere else
 * the focus is the reader's after such an act, nowhere included: a line drawn after they pressed
 * blank space, or Tab from the outline to the page's body, takes none, as the row takes none; one
 * drawn after they pressed a control outside the box leaves the focus on that control; and one
 * drawn after a change they did not make took the focus to the page's body leaves it there.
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
