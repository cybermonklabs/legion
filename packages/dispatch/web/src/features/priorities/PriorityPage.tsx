import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { ChipText, DisclosureButton } from "@legion/design/ui";
import { usePrefetchQuery, useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, Suspense, useEffect, useMemo, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { prioritiesQuery, userStateQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { HEADING_BOX, InPlaceField } from "../../components/InPlaceField";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { useKeymapScope } from "../../hooks/keymap";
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

const WORK_PREFIX = "w";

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

function BackLink(): ReactNode {
  return (
    <Link className={`text-sm ${linkText} ${linkHoverText}`} to={PRIORITIES_PATH}>
      ‹ Priorities
    </Link>
  );
}

function Drawn({ onDrawn }: { onDrawn: () => void }): ReactNode {
  useEffect(onDrawn, [onDrawn]);
  return null;
}

export function PriorityPage(): ReactNode {
  const { id = "" } = useParams();
  return <PriorityView id={id} key={id} />;
}

function PriorityView({ id }: { id: string }): ReactNode {
  const priorities = useQuery(prioritiesQuery());
  usePrefetchQuery(userStateQuery());
  const listing = useMemo<AdvancesListing>(() => ({ advances: id }), [id]);
  const [tableDrawn] = useState(() => Promise.withResolvers<void>());
  const work = useListingRead(listing, true, id !== "", { partsAfter: tableDrawn.promise });
  useKeymapScope("project");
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
  const titles = usePriorityTitles(priorities.data?.items);
  const { item, owners } = useMemo(() => {
    const items = buildPriorityItems(priorities.data?.items ?? []);
    return {
      item: items.find((candidate) => candidate.priority.id === id),
      owners: [...new Set(items.map(ownerOf))].sort((a, b) => a.localeCompare(b)),
    };
  }, [priorities.data, id]);
  const { engine, failed } = useLoadedEngine();

  if (priorities.isPending || (engine === undefined && !failed)) {
    return <LoadingSkeleton label="Loading the priority" />;
  }
  if (priorities.isError)
    return (
      <QueryError
        error={priorities.error}
        message="Could not load the priority."
        onRetry={() => priorities.refetch()}
        retrying={priorities.isFetching}
      />
    );
  if (item === undefined)
    return (
      <EmptyState label="Priority empty state" message="No priority of that id is written.">
        <BackLink />
      </EmptyState>
    );
  return (
    <PriorityShown
      byProject={byProject}
      item={item}
      listing={listing}
      onTableDrawn={tableDrawn.resolve}
      owners={owners}
      titles={titles}
      work={work}
    />
  );
}

const PriorityShown = memo(function PriorityShown({
  byProject,
  item,
  listing,
  onTableDrawn,
  owners,
  titles,
  work,
}: {
  byProject: ReadonlyMap<string, readonly string[]> | undefined;
  item: PriorityItem;
  listing: AdvancesListing;
  onTableDrawn: () => void;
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
  const [ownerNoticeAt, setOwnerNoticeAt] = useState<HTMLElement | null>(null);
  const shown = useMemo(() => [id], [id]);
  const { canWrite, describe, keep, kept, keptMadeOn, patch, rename } = usePriorityWrites(shown);
  const keptDescription = kept(id, "description", description);

  return (
    <div className="flex flex-col gap-6 lg:flex-row">
      <div className="min-w-0 flex-1 space-y-3">
        <BackLink />
        <header className={`min-w-0 rounded-lg border p-3 ${card}`} data-testid="priority-header">
          {}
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
            ) : owner.trim() === "" ? (
              <ChipText label={ownerOf(item)} size="page" wrap />
            ) : (
              <ChipText label="Owner" size="page" value={{ value: ownerOf(item) }} wrap />
            )}
          </div>
          <div className="empty:hidden" ref={setOwnerNoticeAt} />
        </header>

        {}
        <section aria-label="Description" className={`rounded-lg border px-4 py-1 ${card}`}>
          <DisclosureButton onClick={() => setOpen((was) => !was)} open={open}>
            {open ? "Description" : "Description, closed"}
          </DisclosureButton>
          {}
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
          {}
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
            <Drawn onDrawn={onTableDrawn} />
          </Suspense>
        </section>
      </div>
      <PriorityMargin id={id} />
    </div>
  );
});
