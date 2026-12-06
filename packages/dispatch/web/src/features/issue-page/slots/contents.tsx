import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
} from "react";
import { createPath, parsePath, useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { whereTheReaderIs } from "../../doc/readers-place";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useAddressTarget } from "../address-target";
import { useContentsChosen } from "../contents-chosen";
import { producingMessages } from "../contents-entries";
import { entriesAtOrBefore, readerPlaceNode, useReaderPlaceEntry } from "../current-point";
import { useDecisionsEntries } from "../decisions-filter/decisions-entries";
import { decisionsIndex } from "../decisions-filter/decisions-index";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { DECISIONS_STATES, narrowedParts, partWord } from "../decisions-filter/decisions-states";
import { useLastFocusedNodeId } from "../focused-node";
import { useHeadingGroup } from "../heading-groups";
import {
  ContentsList,
  contentsEntryIds,
  contentsOf,
  type IndexLine,
  IndexSection,
} from "../IssueContents";
import { briefCounts, IssueThreeThings } from "../IssueThreeThings";
import { FOOT_HEIGHT_PROPERTY, IDENTITY_HEIGHT_PROPERTY } from "../identity-block";
import {
  blockPath,
  type IssueAddress,
  issueAddress,
  keepingTheView,
  noStatementPath,
  partPath,
  presetPath,
  wordsQuery,
} from "../issue-address";
import { lineWordsRaw, type TreeNode } from "../issue-tree";
import { NoTooltips } from "../NoTooltips";
import { type LineNames, useIssueNames } from "../one-line";
import { useOutlineReads } from "../outline-reads";
import { useAskOutline, useFocusBranch } from "../outline-request";
import { CONTROL_LABELS, SPEC_WORDS, VERIFICATION_WORDS } from "../page-words";
import { presetView } from "../presets";
import type { SlotProps } from "../slot-props";
import { landOnGroup } from "../spec-filter/address-landing";
import { specIndex, statementNumbers } from "../spec-filter/spec-index";
import { MARK_TONES, markToken, markWord, SPEC_STATES } from "../spec-filter/spec-states";
import { specSummary } from "../spec-summary";
import { nodeRowSelectorOf } from "../tree-focus";
import { pathTo } from "../tree-fold";
import { NO_STATEMENT_GROUP } from "../verification-filter/no-statement-group";
import { verificationReading } from "../verification-filter/statement-state";
import { queryTyped } from "../verification-filter/VerificationFilterBody";
import { childChecks, verificationIndex } from "../verification-filter/verification-index";
import { drawnReading, VERIFICATION_STATES } from "../verification-filter/verification-states";
import { stateIn, useStateOn } from "../view-row-tools";
import type { ReaderRow } from "./body";
import { useVerificationReads } from "./view-verification";

/**
 * The contents slot: the sections the page's Contents pane holds from 1024 px up and its Outline
 * sheet holds wherever the pane does not stand (`contents-frame.tsx`), beside Conversation and
 * under every view that draws the Contents list (R1, R2, part T's R13, design part 3.2), each
 * under a heading line that sticks under the pane's or the sheet's head and folds and opens its
 * section for the load. From the top: the issue's three sentences under "In short" and the two
 * rows under them (`IssueThreeThings`), in the pane alone (`ContentsSentences`), since wherever
 * the pane does not stand the view draws them above its first row; the view's index under Spec,
 * Verification and Decisions (`ViewIndex`); then the Contents list of each question and each
 * thread the reader began (`ContentsList`). One line carries the current mark, the reader's place
 * (the architect's ruling 1): under a view with an index, the index line of the group at the top
 * of the column (`useHeadingGroup`), the index's first line at the view's top; under every other
 * view, the Contents entry of the row there (`useReaderPlaceEntry`).
 *
 * The list reads the tree the outline draws (`useIssueTree`), as the Conversation view leaves it
 * with the words filter's `?q=`. An entry chosen writes one entry of the reader's history: the
 * address of its node in the conversation (`conversationPath`, the address Spec, Plan's chart and
 * Decisions go to a node by: an ask's, a comment's or a message's own), with the words filter
 * kept, which the outline lands on as it lands on every address that names a node. Before it,
 * the entry the reader leaves records the row they had there (`body.tsx`'s `ReaderRow`): the node
 * the focus was last on, else the row at the column's top; the entry it writes records the
 * entry's own node. The browser's Back comes back to the address the reader was at and lands on
 * the row it records, and Forward on the entry's (plan v22, check `c-contents-back`). A choice at
 * the address the reader is at replaces it, as a link to it does (`RowText.tsx`'s
 * `useFollowInPlace`), so a second choice of an entry adds nothing to Back. It also sends the
 * outline to the node through the outline's own request (`useAskOutline`), which Focus branch
 * zooms by, then closes the Outline sheet the list is drawn in (`useContentsChosen`), which does
 * nothing in the pane. Focus branch is the outline's own (`useFocusBranch`), so the pane and the
 * sheet share it.
 *
 * A press on a line of the view's index writes one entry of the history as an entry of Contents
 * does (`writeEntry`, the one mechanism of both): the address of the line's group, the
 * statement's block fragment under Spec and Verification, which Back leaves for the address and
 * the place of before the press and Forward comes back to, with the group at the column's top.
 */
export function ContentsSlot({ issue, route }: SlotProps): ReactNode {
  const tree = useContentsTree({ issue, route });
  const { address, namesHeld, readsHeld, root, summary } = tree;
  // The sentences are drawn from the summary node's reading (`TreeNode.tree`), which comes with
  // the batched names read, and that read waits until no read of the tree is still out - the
  // plan's blocks, the comments, the messages and the reader's login among them
  // (`useIssueTree.ts`) - so until then "In short" draws its heading and the labels of its two
  // rows, with nothing under them. The rows count over the same tree and the same words filter
  // as the view row does, once it may be counted (`briefCounts`).
  const counts = useMemo(
    () => briefCounts({ namesHeld, readsHeld, root }, address.filter),
    [address.filter, namesHeld, readsHeld, root]
  );
  // What a reference the sentences and the entries cite is named by: the names the page
  // published, as the node's row in the outline names it (`referenceStandIns`).
  const lineNames = useIssueNames(issue.key);
  const ask = useAskOutline();
  const [focusBranch, setFocusBranch] = useFocusBranch();
  const chosen = useContentsChosen();
  const sentences = useContext(ContentsSentences);
  const entry = useReaderPlaceEntry(usePlaceEntries(tree));
  // Under a view with an index, the reader's place is the index line of the group at the top of
  // the column, which the heading line names, and no Contents entry carries it (the architect's
  // ruling 1).
  const group = useHeadingGroup();
  const indexed = hasIndex(address.preset);
  const navigate = useNavigate();
  // The address the reader is at, which a choice of the entry it already names replaces.
  const here = useLocation();
  // The node the focus was last on, the row the reader had (`LastFocusedRow`).
  const lastFocused = useRef<string | undefined>(undefined);
  // One entry of the reader's history, which a press of a Contents entry (`onGo`) and a press of a
  // line of the view's index (`toGroup`) write alike, so one mechanism serves both. The row the
  // reader had - the node the focus was last on, where its row stands on the screen, else the row
  // at the column's top, else the focused one where no row stands there - is recorded on the entry
  // they leave, beside what it holds already, as the words box's mark of its following
  // (`slots/following.ts`); and where the page stood at its very top, that the top was theirs,
  // which Back gives back (`body.tsx`'s `ReaderRow`). A focus the reader scrolled away from is no
  // row they had: the page's opening focuses its first row, and Back from a place 2,048 to 5,400
  // px down went to that first row. Then `to` is pushed, with `entryRow` on the entry it writes
  // where it names a node. A press at the address the reader is at replaces it, as a link to it
  // does (`RowText.tsx`'s `useFollowInPlace`), so a second press adds nothing to Back.
  const writeEntry = useCallback(
    (to: string, entryRow: ReaderRow | undefined): void => {
      const state = entryRow === undefined ? undefined : { state: entryRow };
      if (to === createPath(here)) {
        navigate(to, { replace: true, ...state });
        return;
      }
      const focused = lastFocused.current;
      const had =
        focused !== undefined && rowOnScreen(focused) ? focused : (readerPlaceNode() ?? focused);
      if (had !== undefined) {
        const held: ReaderRow = { readerRow: had, readerTop: whereTheReaderIs(null) === 0 };
        const kept = typeof here.state === "object" && here.state !== null ? here.state : {};
        navigate(createPath(here), { replace: true, state: { ...kept, ...held } });
      }
      navigate(to, state);
    },
    [here, navigate]
  );
  // A line of the index writes one entry of the reader's history (`writeEntry`), closes the sheet,
  // then brings its group to the top of the column, a frame later, once the sheet has given the
  // focus back (`landOnGroup`: the focus on the group's first row as a view's opening focus, which
  // the row does not place itself on screen for). The frame is asked for before the entry is
  // written, so it runs before the frame in which the view lands on the address the entry names
  // (`useGroupLanding`, and a statement's own landing). The entry's address is the line's
  // (`IndexLine.href`) with the reader's words and state kept, since the press stays in the view:
  // a statement's `#b-` block (`blockPath`), a part of Decisions' `#part-<part>` and Verification's
  // `#no-statement` (`partPath`, `noStatementPath`), each of which the page reads as the group it
  // names and lands the group on again at Forward, in a copy of the address and in a new tab.
  const toGroup = useCallback(
    (line: IndexLine) => {
      requestAnimationFrame(() => {
        const group = document.querySelector<HTMLElement>(line.target);
        if (group !== null) landOnGroup(group);
      });
      // A statement is a node, whose row the entry records as it does a Contents entry's; a part
      // and the checks that serve no statement are groups, which no row stands for.
      const { hash, pathname } = parsePath(line.href);
      const node = hash?.startsWith("#b-") === true;
      writeEntry(
        keepingTheView(`${pathname ?? ""}${hash ?? ""}`, here.search),
        node ? { readerRow: line.id } : undefined
      );
      chosen();
    },
    [chosen, here.search, writeEntry]
  );
  return (
    <NoTooltips>
      <LastFocusedRow into={lastFocused} />
      {sentences ? (
        <IssueThreeThings
          counts={counts}
          issueKey={issue.key}
          lineNames={lineNames}
          look="contents"
          summary={summary}
        />
      ) : null}
      <ViewIndex
        address={address}
        issue={issue}
        lineNames={lineNames}
        onChosen={toGroup}
        place={group}
        root={root}
      />
      <ContentsList
        current={indexed ? undefined : entry}
        focusBranch={focusBranch}
        {...(indexed ? { indexPlace: { group } } : {})}
        lineNames={lineNames}
        onFocusBranch={(current) => {
          setFocusBranch(!focusBranch);
          ask(current, !focusBranch);
        }}
        onGo={(id) => {
          ask(id, focusBranch);
          const node = pathTo(tree.view, id)?.at(-1);
          const path = node === undefined ? undefined : conversationPath(node);
          if (path !== undefined) {
            const to = createPath({ ...parsePath(path), search: wordsQuery(address.filter) });
            writeEntry(to, { readerRow: id });
          }
          chosen();
        }}
        producing={tree.producing}
        root={tree.view}
      />
    </NoTooltips>
  );
}

/** Keeps in `into` the id of the node the focus was last on (`useLastFocusedNodeId`), the row
 *  the reader had, which a choice of an entry records on the entry of the history it leaves. A
 *  component of its own, so a move of the focus draws it alone and not the whole list. */
function LastFocusedRow({ into }: { into: RefObject<string | undefined> }): ReactNode {
  const id = useLastFocusedNodeId();
  useEffect(() => {
    into.current = id;
  }, [id, into]);
  return null;
}

/** Whether a row of node `id` in the content column stands on the screen now, some of it between
 *  what stays at the top and the box at the foot, by the heights the page publishes for them, as
 *  the page's one rule reads them (`identity-block.ts`'s `bringOnScreen`). Any row of it: a check
 *  of the Verification view that serves several statements is drawn whole under one and as a line
 *  under each other, all under its node id, and the one the reader focused may be a line on the
 *  screen below its whole row, which the reader scrolled away from. */
function rowOnScreen(id: string): boolean {
  const rows = document.querySelectorAll<HTMLElement>(
    `[data-testid="issue-column"] ${nodeRowSelectorOf(id)}`
  );
  if (rows.length === 0) return false;
  const published = getComputedStyle(document.documentElement);
  const height = (property: string) => Number.parseFloat(published.getPropertyValue(property)) || 0;
  const top = height(IDENTITY_HEIGHT_PROPERTY);
  const bottom = window.innerHeight - height(FOOT_HEIGHT_PROPERTY);
  return [...rows].some((row) => {
    const box = row.getBoundingClientRect();
    return box.bottom > top && box.top < bottom;
  });
}

/**
 * Whether the Contents slot draws the issue's three sentences above its sections: so where none
 * is given, as in the Contents pane, and not in the Outline sheet, which provides false, since
 * wherever the pane does not stand the view draws them above its first row (part T's R13, root
 * R8). Declared here and not by the frame that draws the sheet (`contents-frame.tsx`), because
 * that frame draws this slot.
 */
export const ContentsSentences = createContext(true);

/** What the Contents list is read from (`useContentsTree`). */
interface ContentsTree {
  readonly address: IssueAddress;
  readonly namesHeld: boolean;
  readonly producing: ReadonlySet<string>;
  readonly readsHeld: boolean;
  /** The whole tree. */
  readonly root: TreeNode;
  readonly summary: TreeNode | undefined;
  /** The tree as the Conversation view leaves it with the words filter. */
  readonly view: TreeNode;
  /** Who is reading, read as the tree reads it. */
  readonly viewer: string | undefined;
}

/** The tree the Contents list is read from: the outline's, as the Conversation view leaves it
 *  with the words filter's `?q=`, whatever view is on, and what it is read with. */
function useContentsTree({ issue, route }: SlotProps): ContentsTree {
  const { hash, search } = useLocation();
  const specSlug = primarySpec(issue)?.slug ?? "";
  const address = issueAddress(route, search, hash, specSlug);
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  const summary = useMemo(() => specSummary(root, specSlug), [root, specSlug]);
  const view = useMemo(
    () => presetView(root, "conversation", address.filter, undefined, summary?.id).root,
    [address.filter, summary, root]
  );
  // Whether a message produced a node is read over the whole tree: the words filter's view drops
  // the node a matching message produced (`isContentsEntry`).
  const producing = useMemo(() => producingMessages(root), [root]);
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  return { address, namesHeld, producing, readsHeld, root, summary, view, viewer };
}

/** The Contents entry at or before each node of the whole tree, in its order
 *  (`entriesAtOrBefore`), over the entries the list draws: read once per tree, so the slot draws
 *  again only when the reader's place moves to another entry. */
function usePlaceEntries({
  producing,
  root,
  view,
  viewer,
}: ContentsTree): ReadonlyMap<string, string | undefined> {
  const entries = useMemo(
    () => contentsEntryIds(contentsOf(view, viewer, producing)),
    [producing, view, viewer]
  );
  return useMemo(() => entriesAtOrBefore(root, entries), [entries, root]);
}

/** Where a group of the view is drawn: its own element (`data-group`, which each of
 *  Verification's and Decisions' groups carries), else, on Spec, which marks none, the
 *  statement's row (`fallback`). */
function groupTarget(id: string, fallback?: string): string {
  const own = `[data-issue-page] [data-group="${CSS.escape(id)}"]`;
  return fallback === undefined ? own : `${own}, [data-issue-page] ${fallback}`;
}

/** What the view's index reads, beside the view on. */
interface IndexProps {
  readonly address: IssueAddress;
  readonly issue: IssueDetails;
  readonly lineNames: LineNames;
  readonly onChosen: (line: IndexLine) => void;
  /** The group at the top of the column, whose line carries the reader's place
   *  (`IndexSection`). */
  readonly place: string | undefined;
  readonly root: TreeNode;
}

/** Whether the view `preset` draws an index (`ViewIndex`): its index line, and not a Contents
 *  entry, carries the reader's place. */
function hasIndex(preset: IssueAddress["preset"]): boolean {
  return preset === "spec" || preset === "verification" || preset === "decisions";
}

/**
 * The view's index (design part 3.2): Spec's statements, Verification's statements with their
 * checks and the checks that serve none, Decisions' parts; Conversation, Plan, Dashboard and
 * Threads draw none (`hasIndex`). Each is read from the reads its view already holds and by its
 * view's own model, so it costs no request and narrows with the view's filter.
 */
function ViewIndex(props: IndexProps): ReactNode {
  switch (props.address.preset) {
    case "spec":
      return <SpecIndex {...props} />;
    case "verification":
      return <ChecksIndex {...props} />;
    case "decisions":
      return <PartsIndex {...props} />;
    default:
      return null;
  }
}

/** Spec's statements: the number, the state's word with its shape in a box as wide as "No
 *  check", and the first line (`spec-index.ts`), the line saying the state before the first line
 *  (`IndexLine.stated`), narrowed as the view is by the mark its Filter menu has on
 *  (`spec-states.ts`). The statements are read again only where the reads or the view change,
 *  and a press in the Filter menu only narrows them. */
function SpecIndex({ address, issue, lineNames, onChosen, place, root }: IndexProps): ReactNode {
  const { named } = useAddressTarget(root, address);
  const { checks } = useVerificationReads(issue.key);
  const on = stateIn(SPEC_STATES, useStateOn());
  const statements = useMemo(
    () => specIndex({ checks, root, view: presetView(root, "spec", address.filter, named).root }),
    [address.filter, checks, named, root]
  );
  const lines = useMemo(
    () =>
      statements
        .filter((line) => on === undefined || line.mark === on)
        .map(
          (line): IndexLine => ({
            href: blockPath(line.node, "spec") ?? presetPath(issue.key, "spec"),
            id: line.node.id,
            ...(line.number === undefined ? {} : { lead: String(line.number) }),
            parts: [
              {
                glyph: { token: markToken(line.mark), tone: MARK_TONES[line.mark] },
                key: "mark",
                least: markWord("no_check"),
                words: markWord(line.mark),
              },
            ],
            stated: true,
            target: groupTarget(line.node.id, nodeRowSelectorOf(line.node.id)),
            words: lineWordsRaw(line.node),
          })
        ),
    [issue.key, on, statements]
  );
  return (
    <IndexSection
      heading={CONTROL_LABELS.index_spec}
      lineNames={lineNames}
      lines={lines}
      onChosen={onChosen}
      place={place}
    />
  );
}

/** Verification's statements, each with the number, its checks' counts by state in the header's
 *  order with its child issues' checks after them, then its first line (`IndexLine.stated`), and
 *  last the checks that serve no statement, with their count (`verification-index.ts`): what the
 *  view draws, read by its own rule (`verification-states.ts`'s `drawnReading`), so the index
 *  lists the statements the view draws, narrowed by the state its Filter menu has on, with the
 *  counts its group headings say. The readings are read again only where the reads or the view
 *  change, and a press in the Filter menu only narrows them. */
function ChecksIndex({ address, issue, lineNames, onChosen, place, root }: IndexProps): ReactNode {
  const { named } = useAddressTarget(root, address);
  const { checks } = useVerificationReads(issue.key);
  const on = stateIn(VERIFICATION_STATES, useStateOn());
  // The query's reading and the issue's, as the view's slot and body read them
  // (`view-verification.tsx`, `VerificationFilterBody`): one where no query is typed.
  const readings = useMemo(() => {
    const read = verificationReading({
      checks,
      view: presetView(root, "verification", address.filter, named).root,
    });
    const queried = queryTyped(address.filter);
    const whole = queried
      ? verificationReading({ checks, view: presetView(root, "verification", "", named).root })
      : read;
    return { queried, read, whole };
  }, [address.filter, checks, named, root]);
  const numbers = useMemo(() => statementNumbers(root), [root]);
  const lines = useMemo(() => {
    const drawn = drawnReading(readings.read, readings.whole, readings.queried, on);
    const statements = new Map(drawn.statements.map((statement) => [statement.node.id, statement]));
    return verificationIndex(drawn, numbers).map((line): IndexLine => {
      const states = line.states.map(({ count, state }) => ({
        key: state,
        words: `${count} ${VERIFICATION_WORDS.counted[state]}`,
      }));
      if (line.node === undefined) {
        return {
          href: noStatementPath(issue.key),
          id: NO_STATEMENT_GROUP,
          parts: [{ key: "count", words: String(line.checks) }, ...states],
          stated: false,
          target: groupTarget(NO_STATEMENT_GROUP),
          words: VERIFICATION_WORDS.serve_no_statement,
        };
      }
      const children = childChecks(statements.get(line.node.id), on);
      return {
        href: blockPath(line.node, "verification") ?? presetPath(issue.key, "verification"),
        id: line.node.id,
        ...(line.number === undefined ? {} : { lead: String(line.number) }),
        parts:
          children === 0
            ? states
            : [...states, { key: "children", words: `${children} ${SPEC_WORDS.in_child_issues}` }],
        stated: true,
        target: groupTarget(line.node.id),
        words: lineWordsRaw(line.node),
      };
    });
  }, [issue.key, numbers, on, readings]);
  return (
    <IndexSection
      heading={VERIFICATION_WORDS.checks}
      lineNames={lineNames}
      lines={lines}
      onChosen={onChosen}
      place={place}
    />
  );
}

/** Decisions' parts with their counts (`decisions-index.ts`), each named as the view heads it
 *  (`decisions-states.ts`'s `partWord`), and narrowed as the view is by the part its Filter menu
 *  has on. */
function PartsIndex({ address, issue, lineNames, onChosen, place, root }: IndexProps): ReactNode {
  const { named } = useAddressTarget(root, address);
  const reader = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const view = useMemo(
    () => presetView(root, "decisions", address.filter, named).root,
    [address.filter, named, root]
  );
  const { parts } = useDecisionsEntries({ issue, reader, root, view });
  const on = stateIn(DECISIONS_STATES, useStateOn());
  const lines = useMemo(
    () =>
      decisionsIndex(narrowedParts(parts, on)).map(
        ({ count, part }): IndexLine => ({
          href: partPath(issue.key, part),
          id: part,
          parts: [{ key: "count", words: String(count) }],
          stated: false,
          target: groupTarget(part),
          words: partWord(part),
        })
      ),
    [issue.key, on, parts]
  );
  return (
    <IndexSection
      heading={CONTROL_LABELS.index_decisions}
      lineNames={lineNames}
      lines={lines}
      onChosen={onChosen}
      place={place}
    />
  );
}
