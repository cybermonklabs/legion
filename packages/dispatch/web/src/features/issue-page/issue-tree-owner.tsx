import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { TREE_FILTERS } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { createAgentTitleSelector } from "../refs/agent-registry";
import { AgentTitleScope } from "../refs/agent-title-scope";
import { askForTask } from "./drawn-in-slices";
import { HeldChipLinesProvider } from "./held-chip-lines";
import { prepareOutlineReads } from "./outline-derived";
import {
  askForViewTree,
  firstScreenReadings,
  type IssueTreeView,
  useIssueTree,
} from "./useIssueTree";
import { useTellTreeBuilding } from "./view-press";

/** The tree the page's owner holds (`IssueTreeOwnerProvider`), with the key of the issue it is
 *  the tree of. */
interface OwnedTree {
  readonly key: string;
  readonly tree: IssueTreeView;
}

/** The owner's tree as it is, for every reader under the stage (`useOwnedIssueTree`); none where
 *  no owner stands above. */
const IssueTreeOwner = createContext<OwnedTree | undefined>(undefined);

/** The owner's tree as it published it to the rest of the page (`usePublishedLater`), for every
 *  reader outside the stage; none where no owner stands above. */
const IssuePageTree = createContext<OwnedTree | undefined>(undefined);

/**
 * The owner of the issue's tree: the page's root mounts it once, around the slots it draws
 * (`IssueOutlinePage.tsx`), and it runs `useIssueTree` for the page, so every slot under it that
 * draws from the tree reads this one answer (`useOwnedIssueTree`). The view row, the Contents pane
 * and the outline each ran `useIssueTree` of their own on every render of a load of
 * Conversation, and each view's slot ran one again as a press mounted it; now only the owner runs
 * it, and a press on a view mounts no reader that builds the tree again. The owner reads the
 * address as each of those readers did (`useTreeRead`), so it holds the tree of the view the
 * address draws, Graph's read in Graph, and the reads, the names it publishes and the trees it
 * builds are those one reader made before.
 *
 * It holds for every chip under it the line the tree holds for each block it names, so a chip
 * holds its place before the names read names it (`held-chip-lines.tsx`): while the outline's
 * first screen's prefix stands (`IssueTreeView.firstScreen`), the prefix's lines, and the line of
 * a block outside it read from the answer through the placement pass's index
 * (`firstScreenReadings`).
 *
 * The stage's readers - the view the address draws, and what stands above its rows - read the
 * tree in the commit that receives it, so a read that answers draws the view's first screen in
 * that commit. Every other reader - the Contents list and its summary, the view row's counts,
 * Details, the block room - reads it as the owner published it to the rest of the page, a task
 * after that commit (`usePublishedLater`): that commit holds only the work of the view's first
 * screen, and none of the page's around it.
 */
export function IssueTreeOwnerProvider({
  children,
  issue,
}: {
  readonly children: ReactNode;
  readonly issue: IssueDetails;
}): ReactNode {
  // What its readers derive from the whole tree - the held chip lines' index, the outline's view,
  // its thread marks and its waiting question - is worked out in the last slice of a first
  // screen's build, before the publication draws it (`prepareOutlineReads`).
  const tree = useIssueTree(issue, false, prepareOutlineReads);
  const { key } = issue;
  // One value for as long as the tree says the same, so a reader is drawn again only when it
  // changes.
  const owned = useMemo((): OwnedTree => ({ key, tree }), [key, tree]);
  const published = usePublishedLater(owned);
  useViewTreesBuilt(tree);
  // A press on a filter, which draws from the whole tree, reads whether it is still being built.
  useTellTreeBuilding(tree.building);
  const [agentTitles] = useState(createAgentTitleSelector);
  const { firstScreen } = tree;
  return (
    <IssueTreeOwner.Provider value={owned}>
      <IssuePageTree.Provider value={published}>
        <AgentTitleScope select={agentTitles}>
          <HeldChipLinesProvider
            namesFailed={tree.namesFailure !== undefined}
            readingOf={firstScreen === undefined ? undefined : firstScreenReadings(firstScreen)}
            // The Decisions view's tree holds every node the outline's does, and each decision it
            // drafts before its page is read, which a chip of either may name.
            root={firstScreen ?? tree.decisionsRoot}
          >
            {children}
          </HeldChipLinesProvider>
        </AgentTitleScope>
      </IssuePageTree.Provider>
    </IssueTreeOwner.Provider>
  );
}

/**
 * `value` as the rest of the page reads it: the value it held as the page mounted, and from then
 * on each new one in a task of its own after the commit that holds it, at background priority, so
 * input, the frame that commit draws and the slices of its rows go first (`askForTask`). The task
 * commits it there (`flushSync`), so what its readers draw again is that task's own work. Values
 * that come while that task waits are published as one, the latest when it runs, and one that
 * comes after it ran waits for a task of its own.
 */
function usePublishedLater<T>(value: T): T {
  const [published, setPublished] = useState(value);
  const latest = useRef(value);
  latest.current = value;
  const behind = published !== value;
  useEffect(() => {
    if (!behind || published === latest.current) return undefined;
    return askForTask(() => flushSync(() => setPublished(latest.current)), "background");
  }, [behind, published]);
  return published;
}

/**
 * Builds the tree of each filter's view the page holds (`TreeViews.trees`, each built when first
 * read), one after another at background priority, each in slices of at most `SLICE_LIMIT_MS`
 * (`askForViewTree`), once the reads the tree is built from have settled and its names are held,
 * so a press on a held view draws its first screen from a built tree and its commit builds none. A
 * tree changed before its slices ran is built anew from the change on; one built already is a
 * lookup (`useIssueTree.ts`' `builtTree`).
 */
function useViewTreesBuilt({ namesHeld, pending, root }: IssueTreeView): void {
  useEffect(() => {
    const views = root.views;
    const trees = views?.trees;
    if (pending || !namesHeld || views === undefined || trees === undefined) return undefined;
    const held = TREE_FILTERS.filter((filter) => views[filter] !== undefined);
    let cancel: (() => void) | undefined;
    const buildFrom = (at: number): void => {
      const filter = held[at];
      if (filter === undefined) return;
      cancel = askForViewTree(trees, filter, "background", () => {
        void trees[filter];
        buildFrom(at + 1);
      });
    };
    buildFrom(0);
    return () => cancel?.();
  }, [namesHeld, pending, root]);
}

/**
 * The tree of `issue` for a reader of it (`IssueTreeView`): the owner's where an owner of that
 * issue's tree stands above (`IssueTreeOwnerProvider`), and else the reader's own
 * `useIssueTree(issue)`, as every reader built it before the owner. So a slot drawn with no owner
 * above it - a case that mounts one slot under the page's providers - reads, and sends, what it
 * did then, and two such readers still share one tree (`useIssueTree.ts`'s `builtTree`). A reader
 * under the stage (`TreeBuildsContext`) reads the owner's tree as it is, and every other reader
 * the tree the owner published to the rest of the page.
 */
export function useOwnedIssueTree(issue: IssueDetails): IssueTreeView {
  const builds = useContext(TreeBuildsContext);
  // Whether a stage stands above is fixed for a mounted reader's life, as the owner is (below).
  const owned = useContext(builds === undefined ? IssuePageTree : IssueTreeOwner);
  const ownersTree = owned !== undefined && owned.key === issue.key ? owned.tree : undefined;
  // biome-ignore lint/correctness/useHookAtTopLevel: whether an owner of this issue's tree stands above is fixed for a mounted reader's life. The page mounts the owner once, with its slots, under the issue's key (`IssueOutlinePage.tsx`), and hands it and every slot the one issue, so a reader cannot move into or out of it, or to another issue under it, without mounting again.
  const tree = ownersTree ?? useIssueTree(issue, true);
  useTellBuilding(builds, tree.building || tree.openingViewPending);
  return tree;
}

/**
 * Whether any reader of a tree under a stage still builds it from its latest reads
 * (`IssueTreeView.building`, `openingViewPending`). A tree is built in a task of its own after its
 * reads answer (`useIssueTree.ts`), so its rows are drawn a task or more after the reads settle,
 * and a stage that tells its view's first drawing once the reads settle waits on these builds too
 * (`slots/stage.tsx`'s `TellWhenSettled`). Every reader under the stage tells it, of the owner's
 * tree or its own (`useOwnedIssueTree`), so the stage builds no tree and sends no read. It is a
 * store outside React's state, so a build that starts or ends draws nothing again: what waits on
 * it listens to it (`whileTreesBuilt`), so the commit that ends a build - the whole tree's
 * publication among them - is the only commit of its task.
 */
export interface TreeBuilds {
  /** No reader under the stage builds its tree now. */
  readonly idle: () => boolean;
  /** `reader` builds its tree now, or no longer does. */
  readonly set: (reader: object, building: boolean) => void;
  readonly subscribe: (listener: () => void) => () => void;
}

/** A stage's builds (`TreeBuilds`), with no reader building. */
export function newTreeBuilds(): TreeBuilds {
  const building = new Set<object>();
  const listeners = new Set<() => void>();
  return {
    idle: () => building.size === 0,
    set: (reader, is) => {
      const wasIdle = building.size === 0;
      if (is) building.add(reader);
      else building.delete(reader);
      if (wasIdle !== (building.size === 0)) for (const listener of listeners) listener();
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
}

/** The builds of the stage a reader stands under (`TreeBuilds`); none outside a stage. */
export const TreeBuildsContext = createContext<TreeBuilds | undefined>(undefined);

/**
 * Starts `start` while no reader under the stage builds its tree (`TreeBuilds`), and again each
 * time the last build ends, and stops what it started each time a build starts and once the
 * answer is called: as each change reaches `builds`, in the layout effect of the commit that
 * makes it, so no commit is made for it. With no stage above, `start` starts at once. Answers
 * how to stop listening.
 */
export function whileTreesBuilt(
  builds: TreeBuilds | undefined,
  start: () => () => void
): () => void {
  if (builds === undefined) return start();
  let stop: (() => void) | undefined;
  const settle = (): void => {
    if (builds.idle()) {
      stop ??= start();
    } else {
      stop?.();
      stop = undefined;
    }
  };
  settle();
  const unsubscribe = builds.subscribe(settle);
  return () => {
    unsubscribe();
    stop?.();
  };
}

/** Tells `builds`, the stage's above the reader where one stands, whether this reader's tree is
 *  still being built. */
function useTellBuilding(builds: TreeBuilds | undefined, building: boolean): void {
  const [reader] = useState(() => ({}));
  useLayoutEffect(() => {
    if (builds === undefined) return;
    builds.set(reader, building);
    return () => builds.set(reader, false);
  }, [builds, building, reader]);
}
