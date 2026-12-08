import type { IssueCoverageWordsOmitted, NarrowedCheckResults } from "@legion/contracts";
import { type ReactNode, useId, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import type { IssueAskRow, IssueCheckResults, IssueCoverage } from "../../api/types";
import { MOVING_STATUSES } from "../../components/status-glyph";
import { pageHairBorder, pageSegmentBg, pageSegmentProgressBg } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  pageSegmentDoneBg,
} from "../../theme/shell-classes";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { DASHBOARD_WORDS, NODE_TYPE_NAMES } from "../issue-page/page-words";
import type { PageIssue } from "../issue-page/slot-props";
import { citesPost } from "../refs/post-citation";
import { useKnownReferences } from "../refs/reference-names";
import { buildDispatchReference, parseNodeReference, referenceHref } from "../refs/routes";
import { childrenTile, metTile, passedTile, questionsTile, tileList } from "./tiles";
import { useActNames } from "./useDashboardNames";

/** One of the four tiles, by its name in `DASHBOARD_WORDS.tiles`. */
type TileKey = keyof typeof DASHBOARD_WORDS.tiles;

/** One entry of a tile's list: the node its number counts, by its reference, which the entry
 *  links and is named by, and the words it is drawn by until the batched name read answers. */
interface TileEntry {
  readonly before?: string;
  readonly fallback: string;
  readonly ref: string;
}

/** A part of a tile's bar, a share of its whole in one colour. */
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

/** The four tiles' numbers, wholes, bars and entries, from the reads Dashboard holds: the coverage
 *  and the results whole, or narrowed to what the tiles count (dispatch://INFRA-6679 K1, K8). */
export function tileViews({
  asks,
  coverage,
  issue,
  results,
  viewer,
}: {
  asks: readonly IssueAskRow[] | undefined;
  coverage: IssueCoverage | IssueCoverageWordsOmitted | undefined;
  issue: PageIssue;
  results: IssueCheckResults | NarrowedCheckResults | undefined;
  viewer: string | undefined;
}): readonly TileView[] {
  const met = metTile(issue, coverage, results);
  const passed = passedTile(results);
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
      // Done is drawn in the passed colour, a child whose work moves in the progress colour
      // (`MOVING_STATUSES`), and every other status in the bar's own grey.
      bar: children.statuses.map(({ count, status }) => ({
        className:
          status === "done"
            ? pageSegmentDoneBg
            : MOVING_STATUSES.has(status)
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

/** A tile's bar: its number against its whole, as a meter, each part in its own colour. The
 *  number beside it says the same in words, so the colours repeat it. */
function Bar({ name, tile }: { name: string; tile: TileView }): ReactNode {
  return (
    // A bar split into parts, one per status of the children, which a `<meter>` cannot draw.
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

/** The list under a tile: each entry a link to the node, named as every link to it is named,
 *  but a post, an ask, by its own words (`KnownReferences.pointers`), as a `#id` naming it reads
 *  it, never by its citation, which reads the same for every question one asker asked; 20 at a
 *  time with a control that says how many are left. A name is the
 *  node's own, and the page's word for the node's type stands in until the batched name read
 *  answers, and for an ask until its words have projected. A name wraps
 *  inside its entry, a long unbroken one included, and is never cut: Dashboard draws no tooltip
 *  to hold a cut name whole (the layout rule's point 2, `web/src/AGENTS.md`). Below 1280 px,
 *  where a pointer of the device is coarse, the touch floor in `styles.css` makes a link
 *  `inline-flex`, where a cut would draw no ellipsis.
 *  So the link is held to its column, and a child's key keeps its gap from the title there,
 *  where the key is a flex item of its own whose trailing space is dropped. */
function TileList({
  id,
  name,
  onNext,
  pages,
  tile,
}: {
  id: string;
  name: string;
  /** Draws the next `TILE_LIST_STEP` entries, whose names the page reads then. */
  onNext: () => void;
  /** How many steps of the list the tile draws (`tileList`). */
  pages: number;
  tile: TileView;
}): ReactNode {
  const { names, pointers } = useKnownReferences();
  const { left, shown } = tileList(tile.entries, pages);
  return (
    <div className="mt-2 space-y-2">
      <ul aria-label={name} className="space-y-1 text-sm" id={id}>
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
      {left > 0 ? (
        <button
          className={`rounded-lg border px-3 py-1 text-xs font-medium ${pageLineBorder} ${pageMutedText}`}
          onClick={onNext}
          type="button"
          {...pageChrome}
        >
          {`${DASHBOARD_WORDS.next_twenty} · `}
          <span {...authorText}>{left}</span>
          {` ${DASHBOARD_WORDS.left}`}
        </button>
      ) : null}
    </div>
  );
}

function Tile({
  onToggle,
  open,
  tile,
}: {
  /** Opens the tile's list, or shuts it; its first press draws the first entries, whose names
   *  the page reads then (`Tiles`). */
  readonly onToggle: (pages: number | undefined) => void;
  /** How many steps of its list the tile draws, and undefined while it is shut. */
  readonly open: number | undefined;
  readonly tile: TileView;
}): ReactNode {
  const listId = useId();
  const name = DASHBOARD_WORDS.tiles[tile.key];
  return (
    <div className={`rounded-xl border p-3 ${pageHairBorder}`}>
      <button
        aria-controls={open === undefined ? undefined : listId}
        aria-expanded={open !== undefined}
        className="flex w-full flex-col items-start gap-2 text-left"
        onClick={() => onToggle(open === undefined ? 1 : undefined)}
        type="button"
      >
        <span className={`text-xs font-medium ${pageMutedText}`} {...pageChrome}>
          {name}
        </span>
        <span className="flex items-baseline gap-1">
          <span
            className={`text-2xl leading-none font-semibold tabular-nums ${pageInkText}`}
            {...authorText}
          >
            {tile.count}
          </span>
          <span className={`text-xs tabular-nums ${pageQuietText}`} {...pageChrome}>
            {" / "}
            <span {...authorText}>{tile.whole}</span>
          </span>
        </span>
        <Bar name={name} tile={tile} />
      </button>
      {open === undefined ? null : (
        <TileList
          id={listId}
          name={name}
          onNext={() => onToggle(open + 1)}
          pages={open}
          tile={tile}
        />
      )}
    </div>
  );
}

/** Nothing drawn under any tile: what the page reads names for while every tile is shut, and
 *  what it reads them for where the page names every entry on its first load (`names`). */
const NOTHING_DRAWN: readonly string[] = [];

/**
 * Dashboard's third part (dispatch://INFRA-5702/spec#b-r-tiles): four tiles, each a number with a
 * bar of that number against its whole - the statements met, the checks passed, the children
 * done and the open questions whose turn is not the reader's - and a press opens under a tile the
 * list of what its number counts.
 *
 * How many steps of its list each open tile draws is held here, so the page knows what the
 * tiles draw and can name it: under `names="drawn"` the entries a tile draws as it opens, and
 * its next twenty at the press under it, are read then and no sooner (`useActNames`,
 * dispatch://INFRA-6679 K5).
 */
export function Tiles({
  names = "page",
  ...reads
}: Parameters<typeof tileViews>[0] & {
  /** Where the names of the tiles' entries come from: `page`, the page's own batched read,
   *  which names every entry of every tile on its first load, and `drawn`, the names of the
   *  entries a tile draws, read as the tile draws them. */
  readonly names?: "drawn" | "page";
}): ReactNode {
  const { asks, coverage, issue, results, viewer } = reads;
  const tiles = useMemo(
    () => tileViews({ asks, coverage, issue, results, viewer }),
    [asks, coverage, issue, results, viewer]
  );
  const [open, setOpen] = useState<Readonly<Partial<Record<TileKey, number>>>>({});
  const drawn = useMemo(
    () =>
      names === "page"
        ? NOTHING_DRAWN
        : tiles.flatMap((tile) => {
            const pages = open[tile.key];
            return pages === undefined
              ? []
              : tileList(tile.entries, pages).shown.map((one) => one.ref);
          }),
    [names, open, tiles]
  );
  useActNames(issue, drawn);
  return (
    <section aria-label={DASHBOARD_WORDS.parts.progress} className="space-y-2">
      <h2
        className={`text-xs font-semibold tracking-wide uppercase ${pageQuietText}`}
        {...pageChrome}
      >
        {DASHBOARD_WORDS.parts.progress}
      </h2>
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {tiles.map((tile) => (
          <Tile
            key={tile.key}
            onToggle={(pages) => setOpen((held) => ({ ...held, [tile.key]: pages }))}
            open={open[tile.key]}
            tile={tile}
          />
        ))}
      </div>
    </section>
  );
}
