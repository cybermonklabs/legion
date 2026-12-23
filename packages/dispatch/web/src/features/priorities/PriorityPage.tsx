import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, Suspense, useMemo, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { prioritiesQuery } from "../../api/queries";
import { DisclosureToggle } from "../../components/DisclosureToggle";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { issueProject } from "../../lib/issue-key";
import { addressPath, copyAddress } from "../../lib/page-address";
import { card, linkHoverText, linkText, textSecondaryOnCanvas } from "../../theme/shell-classes";
import {
  type AdvancesListing,
  type ListingRead,
  useListingRead,
} from "../project/issues-table-data";
import { selectIssues } from "../project/issues-table-model";
import { buildProjectPath } from "../refs/page-routes";
import { useLoadedEngine } from "../refs/parsed-references";
import { useKeymapScope } from "../shell/keymap";
import { FIELD_CHIP, HEADING_BOX, InPlaceField } from "./InPlaceField";
import { PriorityDescription } from "./PriorityDescription";
import { PriorityIssuesTable } from "./PriorityIssuesTable";
import { PriorityMargin } from "./PriorityMargin";
import {
  buildPriorityItems,
  ownerOf,
  type PriorityItem,
  usePriorityTitles,
} from "./priorities-model";
import { PRIORITIES_PATH } from "./priority-routes";
import { textWriteLabel, usePriorityWrites } from "./priority-writes";

/** The address prefix the work under the priority keeps its own view under. */
const WORK_PREFIX = "w";

/** The work table's own stored layout (`IssuesTable`): the issue, its title, its status and its
 *  project. Every other column is one tick away under Columns, who holds the issue and when it
 *  last changed among them; a project's own table keeps its own layout. The key, the project and
 *  the status are each as wide as what they hold (`fit`), as on each fault list
 *  (`PrioritiesPage.tsx`'s `FAULT_WIDTHS`), so none cuts a key or a pill however wide
 *  production's are. Measured in Chromium in the box a 1280 px window leaves beside the margin,
 *  606 px, a desktop's box (`useTableLayout`), on the review corpus: Key stands at 96 px, its
 *  widest key with the unread dot after it, and at 121 with keys as wide as production's
 *  `INFRA-2947`, which a fixed 96 cut; Project at 65, its header; and Status at 150, its longest
 *  pill, "Needs review". It draws no row's actions after them (`rowActions`), so no empty column
 *  stands at its right: the selection's bar keeps Start next. Title takes all the width they
 *  leave, 251 px there and 226 with production's keys, and wraps (`wrapTitles`) onto up to eight
 *  lines, in which a title of 190 characters reads whole at 226: the work is read by its titles,
 *  which mostly run to 194 characters in production and a few to 1,000, which end in '…' there
 *  with the whole title in its tooltip. It pins the checkbox, the key and Title (`pins`), so its
 *  pinned divider falls after Title as each fault list's does: the registry's pins count the
 *  Priority column this table opens hidden, which in that box left Title no room to stay pinned.
 *  Its key is its own, not the one a scoped table without a layout keeps (`IssuesTable`), whose
 *  stored layouts were written for a project's opening set and would show that set again here. */
const WORK_LAYOUT = {
  key: "priority-page-work",
  opens: ["key", "title", "status", "project"],
  pins: ["select", "key", "title"],
  rowActions: false,
  widths: {
    key: { fit: true },
    project: { fit: true },
    status: { fit: true },
  },
  wrapTitles: true,
} as const;

/** The way back to the priorities page, above the page's header as above an empty page. */
function BackLink(): ReactNode {
  return (
    <Link className={`text-sm ${linkText} ${linkHoverText}`} to={PRIORITIES_PATH}>
      ‹ Priorities
    </Link>
  );
}

/**
 * `/priorities/<id>`: one priority, edited where it is read, in the shape an issue's page takes.
 * The header is a card, as an issue's is (`IssueHeader.tsx`): the title is its heading, in an
 * issue title's type, which a click opens into the box it is written in, and the owner is a chip
 * in the row under it, which a click opens into its field. The description is a card under the
 * header, with its disclosure, and the work under it after that. Each is saved as it is written,
 * because nothing else in Dispatch has an edit mode or a Save button. The order is not a control
 * here: it is the row's own place on the priorities page, which is where it is dragged.
 *
 * The description is an attribute of the priority node and not a Dispatch document, so this
 * page shows no versions, no comments on it and no anchors; there is no delete, since a
 * priority is retired by its state. What happened to it is beside the page, in the margin.
 */
export function PriorityPage(): ReactNode {
  const { id = "" } = useParams();
  // Keyed by the priority: going from one priority's page to another's draws the page afresh,
  // so each field starts from its own priority's text, and the writes the page held for the one
  // before go back to the shell's line (`usePriorityWrites`).
  return <PriorityView id={id} key={id} />;
}

/** The page of the priority `id`: its read, and the priority drawn once the read holds it. */
function PriorityView({ id }: { id: string }): ReactNode {
  const priorities = useQuery(prioritiesQuery());
  // Start the work read with the priorities read. The lazy table uses this same read, and
  // mounting it after an error does not silently retry the request.
  const listing = useMemo<AdvancesListing>(() => ({ advances: id }), [id]);
  const work = useListingRead(listing, true, id !== "");
  // The keys every table is walked with (`j`, `k`, `x`, `o`, Enter), which a table registers
  // in the `project` scope: the work table is the one table this page draws, so they are its.
  useKeymapScope("project");
  // The way out of this scope, in the issue table's own shape: the issues advancing this
  // priority, project by project, each as that project's table narrowed to them. The chip the
  // address raises there names this priority and gives the whole table back when it is removed.
  // Grouped once a read, not once a keystroke in the fields above, and only once the whole read
  // is in, since each link names every key of its project: undefined until then.
  const workRows = work.allIn ? work.data : undefined;
  const byProject = useMemo(() => {
    if (workRows === undefined) return undefined;
    const grouped = new Map<string, string[]>();
    for (const issue of workRows) {
      const project = issueProject(issue.key);
      const keys = grouped.get(project);
      if (keys === undefined) grouped.set(project, [issue.key]);
      else keys.push(issue.key);
    }
    return grouped;
  }, [workRows]);
  // Each priority's title by its id, which the work table's Advances column names every priority
  // a row advances by.
  const titles = usePriorityTitles(priorities.data?.priorities);
  // The priority and every owner the priorities name, which the owner's field offers, built once
  // a read too: the work's first page and its whole read each draw this view again as they land,
  // and the priority as it is shown (`PriorityShown`) draws again only when what it is handed
  // changes.
  const { item, owners } = useMemo(() => {
    const items = buildPriorityItems(priorities.data?.priorities ?? []);
    return {
      item: items.find((candidate) => candidate.priority.id === id),
      owners: [...new Set(items.map(ownerOf))].sort((a, b) => a.localeCompare(b)),
    };
  }, [priorities.data, id]);
  // The description draws its saved text through the renderer's engine in the commit that first
  // draws it (`PriorityDescription`), at the height its editor will have, so the page waits for
  // the engine as it waits for its read: a text drawn later would move the work table under it. A
  // page whose engine failed to load draws without it, and the description draws its text as the
  // characters it is.
  const { engine, failed } = useLoadedEngine();

  if (priorities.isPending || (engine === undefined && !failed)) {
    return <LoadingSkeleton label="Loading the priority" />;
  }
  if (priorities.isError)
    return (
      <QueryError
        error={priorities.error}
        message="Could not load the priority."
        onRetry={() => void priorities.refetch()}
        retrying={priorities.isFetching}
      />
    );
  if (item === undefined)
    return (
      <EmptyState
        action={<BackLink />}
        label="Priority empty state"
        message="No priority of that id is written."
      />
    );
  return (
    <PriorityShown
      byProject={byProject}
      item={item}
      listing={listing}
      owners={owners}
      titles={titles}
      work={work}
    />
  );
}

/**
 * The priority `item` as the page draws it, once the read holds it: its header, its description
 * and the work under it, beside its margin. It is the one part of the page that settles the
 * priority's conflicts with the reader (`usePriorityWrites`), since it draws the fields their
 * texts are offered beside: a page that draws no priority - its read still out or refused, or
 * no priority of its id written - claims none of them, and the shell's line keeps each, the
 * reader's text offered to copy there, rather than a page that offers it nowhere. The read going
 * from under it takes this part off the page, which hands what it claimed back to the line.
 */
const PriorityShown = memo(function PriorityShown({
  byProject,
  item,
  listing,
  owners,
  titles,
  work,
}: {
  /** The keys of the open work advancing the priority, by project, once the work's whole read is
   *  in; undefined until then. */
  byProject: ReadonlyMap<string, readonly string[]> | undefined;
  item: PriorityItem;
  /** The work under the priority, which its table lists. */
  listing: AdvancesListing;
  /** Every owner the priorities name, which the owner's field offers. */
  owners: readonly string[];
  titles: ReadonlyMap<string, string>;
  work: ListingRead;
}): ReactNode {
  const {
    description,
    description_tree: descriptionTree,
    description_tree_exact: descriptionTreeExact,
    id,
    owner,
    title,
  } = item.priority;
  const [open, setOpen] = useState(true);
  // Where the owner's notice of the reader's kept texts is drawn: under the header's row of
  // chips, not inside it.
  const [ownerNoticeAt, setOwnerNoticeAt] = useState<HTMLElement | null>(null);
  // The one priority this page shows, whose conflicts it settles with the reader
  // (`usePriorityWrites`).
  const shown = useMemo(() => [id], [id]);
  const { canWrite, describe, keep, kept, keptMadeOn, patch, rename } = usePriorityWrites(shown);
  const keptDescription = kept(id, "description", description);

  return (
    <div className="flex flex-col gap-6 lg:flex-row">
      <div className="min-w-0 flex-1 space-y-3">
        <BackLink />
        <header className={`min-w-0 rounded-xl border p-3 ${card}`} data-testid="priority-header">
          {/* The title's notice of the reader's kept texts stands under the heading, outside it:
              drawn in it, it would be read as part of the heading's name. Each field's write
              names the server's text the field last took in (`from`), never the page's read,
              which may hold another person's text the field has not taken in yet, and hands on
              the text the edit was made on (`on`); the page says what each kept text's own
              write was made on (`keptMadeOn`). */}
          {canWrite ? (
            <InPlaceField
              closed="heading"
              kept={kept(id, "title", title)}
              keptMadeOn={(text) => keptMadeOn(id, "title", text)}
              label="Title"
              maxLength={ISSUE_TITLE_MAX}
              onKeptChange={(texts) => keep(id, "title", texts)}
              onSave={(next, from, on) =>
                rename(id, next, from, on, textWriteLabel("title", title, next))
              }
              required
              value={title}
            />
          ) : (
            <h1 className={HEADING_BOX}>{title}</h1>
          )}
          <div className="mt-2 flex flex-wrap items-center gap-2">
            {canWrite ? (
              <InPlaceField
                closed="chip"
                label="Owner"
                noticeAt={ownerNoticeAt}
                onSave={(next) =>
                  patch.mutate({
                    id,
                    input: { owner: next },
                    label: `Owner of the priority “${title}”`,
                  })
                }
                options={owners}
                placeholder="Who holds it"
                value={owner}
              />
            ) : (
              <span className={FIELD_CHIP}>
                {owner.trim() === "" ? null : <span className="shrink-0 font-normal">Owner</span>}
                <span>{ownerOf(item)}</span>
              </span>
            )}
          </div>
          <div className="empty:hidden" ref={setOwnerNoticeAt} />
        </header>

        {/* The disclosure's control is 44 px tall around its 20 px line, so the card's padding
            above and below it is that much less than at its sides: its words stand 16 px in from
            each edge, as the card's padding at its sides sets them. */}
        <section aria-label="Description" className={`rounded-xl border px-4 py-1 ${card}`}>
          <DisclosureToggle
            expanded={open}
            label={open ? "Description" : "Description, closed"}
            onToggle={() => setOpen((was) => !was)}
          />
          {/* Drawn while closed too where it keeps the reader's text beside it, so the notice of
              a write another person's change refused is on the page whether it is open or not.
              The card is the editor's box, so the editor draws none of its own. */}
          {open || keptDescription.length > 0 ? (
            <div className="space-y-2 pb-3">
              <PriorityDescription
                boxed={false}
                canWrite={canWrite}
                description={description}
                descriptionTree={descriptionTree}
                descriptionTreeExact={descriptionTreeExact}
                kept={keptDescription}
                keptMadeOn={(text) => keptMadeOn(id, "description", text)}
                label="Description"
                onKeptChange={(texts) => keep(id, "description", texts)}
                onSave={(next, from, on) =>
                  describe(id, next, from, on, textWriteLabel("description", title, next))
                }
                references={item.priority.description_references}
              />
            </div>
          ) : null}
        </section>

        <section aria-label="Work advancing this priority" className="space-y-2">
          {/* The links out of the scope: one line, at one height from the first frame the page
              draws, so the rows under it stay where they first stood. It is empty while the
              work's whole read is out, then holds a link for each project, or says that no open
              issue advances the priority. It never wraps: where the links are wider than it, each
              ends in an ellipsis inside its own box, with its whole words in its title. 20 px, a
              line of its type, and 44 px where a link is (the floor of `styles.css`, on a coarse
              pointer below 1280 px). */}
          <p
            className={`flex h-5 min-w-0 items-center gap-x-3 text-sm touch-floor:h-11 ${textSecondaryOnCanvas}`}
            data-testid="priority-work-links"
          >
            {byProject === undefined ? null : byProject.size === 0 ? (
              <span className="truncate">No open issue advances this priority.</span>
            ) : (
              [...byProject.entries()]
                .sort((a, b) => a[0].localeCompare(b[0]))
                .map(([project, keys]) => (
                  <Link
                    className={`flex min-w-0 ${linkText} ${linkHoverText}`}
                    key={project}
                    title={`Open in ${project}`}
                    to={addressPath(
                      buildProjectPath({ kind: "issues", project }),
                      selectIssues(copyAddress(), keys, title)
                    )}
                  >
                    <span className="truncate">Open in {project}</span>
                  </Link>
                ))
            )}
          </p>
          <Suspense fallback={<LoadingSkeleton label="Loading issues" />}>
            <PriorityIssuesTable
              layout={WORK_LAYOUT}
              listing={listing}
              openRead={work}
              priorityTitles={titles}
              stateKey={WORK_PREFIX}
            />
          </Suspense>
        </section>
      </div>
      <PriorityMargin id={id} />
    </div>
  );
});
