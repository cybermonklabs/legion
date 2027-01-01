import { TextButton } from "@legion/design/ui";
import { type ReactNode, type RefObject, useId, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";

import type { IssueAskRow, IssueCheckResults, IssueCoverage, IssueDetails } from "../../api/types";
import { drawnInProgress } from "../../components/list/status-glyph";
import { pageHairBorder, pageSegmentBg, pageSegmentProgressBg } from "../../theme/classes";
import {
  pageInkText,
  pageMutedText,
  pageQuietText,
  pageSegmentDoneBg,
} from "../../theme/shell-classes";
import {
  drawsWritten,
  entriesDrawn,
  type TreeCounts,
  useTreeCounts,
} from "../conversation-tree/tree-counts";
import type { TreeViewsDrawn } from "../conversation-tree/tree-here";
import { controlOrRow, useFirstNewRow } from "../issue-page/first-new-row";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { DASHBOARD_WORDS, NODE_TYPE_NAMES } from "../issue-page/page-words";
import { ShowNext } from "../issue-page/ShowNext";
import { citesPost } from "../refs/post-citation";
import { useKnownReferences } from "../refs/reference-names";
import { buildDispatchReference, parseNodeReference, referenceHref } from "../refs/routes";
import { PartHeading } from "./PartHeading";
import {
  childrenTile,
  metTile,
  passedTile,
  questionsTile,
  type Tile as TileOf,
  tileList,
} from "./tiles";

type TileKey = keyof typeof DASHBOARD_WORDS.tiles;

interface TileEntry {
  readonly before?: string;
  readonly fallback: string;
  readonly ref: string;
}

interface BarPart {
  readonly className: string;
  readonly count: number;
}

interface TileView {
  readonly bar: readonly BarPart[];
  readonly count: number;
  readonly entries: readonly TileEntry[];
  readonly key: TileKey;
  readonly whole: number;
}

interface TileReads {
  readonly asks: readonly IssueAskRow[] | undefined;
  readonly coverage: IssueCoverage | undefined;
  readonly issue: IssueDetails;
  readonly results: IssueCheckResults | undefined;
  readonly viewer: string | undefined;
  /** Where the issue's views take their entries from, so that a tile counts what its tab counts. */
  readonly views: TreeViewsDrawn;
}

function tileViews({
  asks,
  coverage,
  inTree,
  issue,
  results,
  viewer,
  views,
}: TileReads & { readonly inTree: TreeCounts | undefined }): readonly TileView[] {
  // Only a written check holds results, so the tree's entries join the whole and not the count.
  const ofView = <Entry,>(written: TileOf<Entry>, tree: number | undefined): TileOf<Entry> => ({
    counted: drawsWritten(views) ? written.counted : [],
    whole: entriesDrawn(views, tree, written.whole) ?? 0,
  });
  const met = ofView(metTile(issue, coverage, results), inTree?.spec);
  const passed = ofView(passedTile(results), inTree?.verification);
  const children = childrenTile(issue);
  const questions = questionsTile(asks, viewer);
  const plain = (count: number): readonly BarPart[] => [{ className: pageSegmentDoneBg, count }];
  return [
    {
      bar: plain(met.counted.length),
      count: met.counted.length,
      entries: met.counted.map((statement) => ({
        fallback: NODE_TYPE_NAMES.requirement,
        ref: statement.ref,
      })),
      key: "met",
      whole: met.whole,
    },
    {
      bar: plain(passed.counted.length),
      count: passed.counted.length,
      entries: passed.counted.map((check) => ({ fallback: NODE_TYPE_NAMES.check, ref: check.ref })),
      key: "passed",
      whole: passed.whole,
    },
    {
      bar: children.statuses.map(({ count, status }) => ({
        className:
          status === "done"
            ? pageSegmentDoneBg
            : drawnInProgress(status)
              ? pageSegmentProgressBg
              : pageSegmentBg,
        count,
      })),
      count: children.counted.length,
      entries: children.counted.map((child) => ({
        before: child.key,
        fallback: "",
        ref: buildDispatchReference({ key: child.key, kind: "issue" }),
      })),
      key: "children",
      whole: children.whole,
    },
    {
      bar: plain(questions.counted.length),
      count: questions.counted.length,
      entries: questions.counted.map((ask) => ({
        fallback: NODE_TYPE_NAMES.ask,
        ref: buildDispatchReference({ id: ask.id, key: issue.key, kind: "ask" }),
      })),
      key: "questions",
      whole: questions.whole,
    },
  ];
}

function Bar({ name, tile }: { name: string; tile: TileView }): ReactNode {
  return (
    // biome-ignore lint/a11y/useSemanticElements: a native meter draws one fill, not the parts
    <span
      aria-label={name}
      aria-valuemax={tile.whole}
      aria-valuemin={0}
      aria-valuenow={tile.count}
      className={`flex h-1.5 w-full overflow-hidden rounded-full ${pageSegmentBg}`}
      role="meter"
    >
      {tile.whole === 0
        ? null
        : tile.bar.map((part, index) => (
            <span
              className={`block h-full ${part.className}`}
              // biome-ignore lint/suspicious/noArrayIndexKey: a bar's parts are its order and nothing else
              key={index}
              style={{ width: `${(part.count / tile.whole) * 100}%` }}
            />
          ))}
    </span>
  );
}

function TileList({
  id,
  name,
  tile,
  toggle,
}: {
  id: string;
  name: string;
  tile: TileView;
  toggle: RefObject<HTMLButtonElement | null>;
}): ReactNode {
  const [pages, setPages] = useState(1);
  const { names, pointers } = useKnownReferences();
  const { left, shown } = tileList(tile.entries, pages);
  const { control, list } = useFirstNewRow<HTMLUListElement>({
    onShow: () => setPages((count) => count + 1),
    rows: shown.map((entry) => entry.ref),
    stays: () => toggle.current,
    stopOf: controlOrRow,
  });
  return (
    <div className="mt-2 space-y-2">
      <ul aria-label={name} className="space-y-1 text-sm" id={id} ref={list}>
        {shown.map((entry) => {
          const route = parseNodeReference(entry.ref);
          const href = route === undefined ? undefined : referenceHref(route);
          const named = citesPost(route) ? pointers.get(entry.ref) : names.get(entry.ref);
          const words = named ?? entry.fallback;
          const mark = named === undefined ? pageChrome : authorText;
          return (
            <li className="min-w-0 [overflow-wrap:anywhere]" key={entry.ref} {...mark}>
              {href === undefined ? (
                words
              ) : (
                <Link className={`max-w-full gap-x-1 underline ${pageInkText}`} to={href}>
                  {entry.before === undefined ? null : (
                    <span className={pageMutedText} {...authorText}>
                      {entry.before}{" "}
                    </span>
                  )}
                  {words}
                </Link>
              )}
            </li>
          );
        })}
      </ul>
      <ShowNext
        {...control}
        label={DASHBOARD_WORDS.next_twenty}
        left={left}
        variant="secondary-small"
      />
    </div>
  );
}

function Tile({ tile }: { tile: TileView }): ReactNode {
  const [open, setOpen] = useState(false);
  const listId = useId();
  const toggle = useRef<HTMLButtonElement>(null);
  const name = DASHBOARD_WORDS.tiles[tile.key];
  return (
    <div className={`rounded-lg border p-3 ${pageHairBorder}`}>
      <div className="flex">
        <TextButton
          aria-controls={open ? listId : undefined}
          aria-expanded={open}
          onClick={() => setOpen((shown) => !shown)}
          ref={toggle}
          tone="inherit"
          wrap
        >
          <span className="flex flex-col items-start gap-2">
            <span className={`text-xs font-medium ${pageMutedText}`} {...pageChrome}>
              {name}
            </span>
            <span className="flex items-baseline gap-1">
              <span className={`text-xl font-semibold tabular-nums ${pageInkText}`} {...authorText}>
                {tile.count}
              </span>
              <span className={`text-xs tabular-nums ${pageQuietText}`} {...pageChrome}>
                {" / "}
                <span {...authorText}>{tile.whole}</span>
              </span>
            </span>
            <Bar name={name} tile={tile} />
          </span>
        </TextButton>
      </div>
      {open ? <TileList id={listId} name={name} tile={tile} toggle={toggle} /> : null}
    </div>
  );
}

export function Tiles({ asks, coverage, issue, results, viewer, views }: TileReads): ReactNode {
  const inTree = useTreeCounts(issue.key, views);
  const tiles = useMemo(
    () => tileViews({ asks, coverage, inTree, issue, results, viewer, views }),
    [asks, coverage, inTree, issue, results, viewer, views]
  );
  return (
    <section aria-label={DASHBOARD_WORDS.parts.progress} className="@container/tiles space-y-2">
      <PartHeading>{DASHBOARD_WORDS.parts.progress}</PartHeading>
      <div className="grid grid-cols-2 gap-3 @max-[13rem]/tiles:grid-cols-1 lg:grid-cols-4">
        {tiles.map((tile) => (
          <Tile key={tile.key} tile={tile} />
        ))}
      </div>
    </section>
  );
}
