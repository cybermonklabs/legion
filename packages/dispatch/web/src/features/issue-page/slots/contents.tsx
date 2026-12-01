import { useQuery } from "@tanstack/react-query";
import { createContext, type ReactNode, useCallback, useContext, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useAddressTarget } from "../address-target";
import { useContentsChosen } from "../contents-chosen";
import { producingMessages } from "../contents-entries";
import { entryAtOrBefore, useReaderPlaceNode } from "../current-point";
import { useDecisionsEntries } from "../decisions-filter/decisions-entries";
import { decisionsIndex } from "../decisions-filter/decisions-index";
import { DECISIONS_STATES, narrowedParts, partWord } from "../decisions-filter/decisions-states";
import {
  ContentsList,
  contentsEntryIds,
  contentsOf,
  type IndexLine,
  IndexSection,
} from "../IssueContents";
import { briefCounts, IssueThreeThings } from "../IssueThreeThings";
import { type IssueAddress, issueAddress, presetPath } from "../issue-address";
import { lineWordsRaw, type TreeNode } from "../issue-tree";
import { NoTooltips } from "../NoTooltips";
import { type LineNames, useIssueNames } from "../one-line";
import { useOutlineReads } from "../outline-reads";
import { useAskOutline, useFocusBranch } from "../outline-request";
import { CONTROL_LABELS, NODE_STATE_WORDS, VERIFICATION_WORDS } from "../page-words";
import { presetView } from "../presets";
import type { SlotProps } from "../slot-props";
import { specIndex, statementNumbers } from "../spec-filter/spec-index";
import { markWord, SPEC_STATES } from "../spec-filter/spec-states";
import { specSummary } from "../spec-summary";
import { verificationReading } from "../verification-filter/statement-state";
import { NO_STATEMENT_GROUP, verificationIndex } from "../verification-filter/verification-index";
import { narrowedReading, VERIFICATION_STATES } from "../verification-filter/verification-states";
import { stateIn, useStateOn } from "../view-row-tools";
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
 * thread the reader began (`ContentsList`), its current mark on the entry of the reader's place
 * (`useReaderPlace`).
 *
 * The list reads the tree the outline draws (`useIssueTree`), as the Conversation view leaves it
 * with the words filter's `?q=`. An entry chosen sends the outline to its node through the
 * outline's own request (`useAskOutline`), then closes the Outline sheet the list is drawn in
 * (`useContentsChosen`), which does nothing in the pane. Focus branch is the outline's own
 * (`useFocusBranch`), so the pane and the sheet share it.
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
  const { entry } = usePlaceIn(tree);
  // A line of the index closes the sheet, then brings its group to the top of the column, a frame
  // later, once the sheet has given the focus back, and puts the focus on the group's first row.
  const toGroup = useCallback(
    (line: IndexLine) => {
      chosen();
      requestAnimationFrame(() => {
        const group = document.querySelector<HTMLElement>(line.target);
        if (group === null) return;
        group.scrollIntoView({ block: "start" });
        const row = group.matches(GROUP_ROW) ? group : group.querySelector<HTMLElement>(GROUP_ROW);
        row?.focus({ preventScroll: true });
      });
    },
    [chosen]
  );
  return (
    <NoTooltips>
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
        root={root}
      />
      <ContentsList
        current={entry}
        focusBranch={focusBranch}
        lineNames={lineNames}
        onFocusBranch={(current) => {
          setFocusBranch(!focusBranch);
          ask(current, !focusBranch);
        }}
        onGo={(id) => {
          ask(id, focusBranch);
          chosen();
        }}
        producing={tree.producing}
        root={tree.view}
      />
    </NoTooltips>
  );
}

/**
 * Whether the Contents slot draws the issue's three sentences above its sections: so where none
 * is given, as in the Contents pane, and not in the Outline sheet, which provides false, since
 * wherever the pane does not stand the view draws them above its first row (part T's R13, root
 * R8). Declared here and not by the frame that draws the sheet (`contents-frame.tsx`), because
 * that frame draws this slot.
 */
export const ContentsSentences = createContext(true);

/** The reader's place (design part 3.2): the node of the row at the top of the content column
 *  (`useReaderPlaceNode`), and the Contents entry the current mark stands on for it. */
export interface ReaderPlace {
  /** The nearest Contents entry at or before `node` in the outline's order
   *  (`entryAtOrBefore`); undefined where none is. */
  readonly entry: string | undefined;
  readonly node: string | undefined;
}

/** The reader's place on the issue page, for the pane's and the sheet's current mark and for
 *  the heading line under the view row, whose press goes to the same entry. */
export function useReaderPlace(props: SlotProps): ReaderPlace {
  return usePlaceIn(useContentsTree(props));
}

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

/** The reader's place over `tree`: the entry the list draws at or before the row at the top of
 *  the content column, in the whole tree's order. */
function usePlaceIn({ producing, root, view, viewer }: ContentsTree): ReaderPlace {
  const entries = useMemo(
    () => contentsEntryIds(contentsOf(view, viewer, producing)),
    [producing, view, viewer]
  );
  const node = useReaderPlaceNode();
  const entry = useMemo(() => entryAtOrBefore(root, entries, node), [entries, node, root]);
  return { entry, node };
}

/** A group's first row, which a line of the index puts the focus on. */
const GROUP_ROW = "[data-node-row]";

/** Where a group of the view is drawn: its own element (`data-group`, which each view's group
 *  carries), else, on a view that marks none, a statement's row or a Decisions part's list. */
function groupTarget(id: string, fallback: string): string {
  return `[data-issue-page] [data-group="${CSS.escape(id)}"], [data-issue-page] ${fallback}`;
}

/** What the view's index reads, beside the view on. */
interface IndexProps {
  readonly address: IssueAddress;
  readonly issue: IssueDetails;
  readonly lineNames: LineNames;
  readonly onChosen: (line: IndexLine) => void;
  readonly root: TreeNode;
}

/**
 * The view's index (design part 3.2): Spec's statements, Verification's statements with their
 * checks and the checks that serve none, Decisions' parts; Conversation, Plan, Dashboard and
 * Threads draw none. Each is read from the reads its view already holds and by its view's own
 * model, so it costs no request and narrows with the view's filter.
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

/** Spec's statements: the number, the first line cut at a word, and the state's word
 *  (`spec-index.ts`), narrowed as the view is by the mark its Filter menu has on
 *  (`spec-states.ts`). */
function SpecIndex({ address, issue, lineNames, onChosen, root }: IndexProps): ReactNode {
  const { named } = useAddressTarget(root, address);
  const { checks } = useVerificationReads(issue.key);
  const on = stateIn(SPEC_STATES, useStateOn());
  const lines = useMemo(() => {
    const view = presetView(root, "spec", address.filter, named).root;
    return specIndex({ checks, root, view })
      .filter((line) => on === undefined || line.mark === on)
      .map(
        (line): IndexLine => ({
          after: [{ key: "mark", words: markWord(line.mark) }],
          href: presetPath(issue.key, "spec"),
          id: line.node.id,
          ...(line.number === undefined ? {} : { lead: String(line.number) }),
          target: groupTarget(
            line.node.id,
            `[data-node-row][data-node-id="${CSS.escape(line.node.id)}"]`
          ),
          words: lineWordsRaw(line.node),
        })
      );
  }, [address.filter, checks, issue.key, named, on, root]);
  return (
    <IndexSection
      heading={CONTROL_LABELS.index_spec}
      lineNames={lineNames}
      lines={lines}
      onChosen={onChosen}
    />
  );
}

/** Verification's statements with their checks' counts by state, and last the checks that
 *  serve no statement, with their count (`verification-index.ts`), narrowed as the view is by
 *  the state its Filter menu has on (`verification-states.ts`). */
function ChecksIndex({ address, issue, lineNames, onChosen, root }: IndexProps): ReactNode {
  const { named } = useAddressTarget(root, address);
  const { checks } = useVerificationReads(issue.key);
  const on = stateIn(VERIFICATION_STATES, useStateOn());
  const lines = useMemo(() => {
    const view = presetView(root, "verification", address.filter, named).root;
    const numbers = statementNumbers(root);
    return verificationIndex(
      narrowedReading(verificationReading({ checks, view }), on),
      numbers
    ).map((line): IndexLine => {
      const after = line.states.map(({ count, state }) => ({
        key: state,
        words: `${count} ${NODE_STATE_WORDS.check[state]}`,
      }));
      if (line.node === undefined) {
        return {
          after: [{ key: "count", words: String(line.checks) }, ...after],
          href: presetPath(issue.key, "verification"),
          id: NO_STATEMENT_GROUP,
          target: groupTarget(NO_STATEMENT_GROUP, "[data-verification-body]"),
          words: VERIFICATION_WORDS.serve_no_statement,
        };
      }
      return {
        after,
        href: presetPath(issue.key, "verification"),
        id: line.node.id,
        ...(line.number === undefined ? {} : { lead: String(line.number) }),
        target: groupTarget(
          line.node.id,
          `[data-node-row][data-node-id="${CSS.escape(line.node.id)}"]`
        ),
        words: lineWordsRaw(line.node),
      };
    });
  }, [address.filter, checks, issue.key, named, on, root]);
  return (
    <IndexSection
      heading={VERIFICATION_WORDS.checks}
      lineNames={lineNames}
      lines={lines}
      onChosen={onChosen}
    />
  );
}

/** Decisions' parts with their counts (`decisions-index.ts`), each named as the view heads it
 *  (`decisions-states.ts`'s `partWord`), and narrowed as the view is by the part its Filter menu
 *  has on. */
function PartsIndex({ address, issue, lineNames, onChosen, root }: IndexProps): ReactNode {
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
          after: [{ key: "count", words: String(count) }],
          href: presetPath(issue.key, "decisions"),
          id: part,
          target: groupTarget(part, `[data-decisions-part="${part}"]`),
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
    />
  );
}
