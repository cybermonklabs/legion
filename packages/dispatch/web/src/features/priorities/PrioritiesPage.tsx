import { useQuery } from "@tanstack/react-query";
import {
  type ComponentProps,
  lazy,
  type ReactNode,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";
import { useErrorReplaces } from "../../api/page-error";
import { prioritiesQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { focusLost, landWhole } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { armBarFor } from "../../components/narrow-bar";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { Tabs, tabButtonId } from "../../components/Tabs";
import { useIsHuman } from "../../hooks/useIsHuman";
import {
  addressWithParam,
  useAddressNavigate,
  useAddressParams,
  useAddressUpdate,
  usePageAddress,
} from "../../lib/page-address";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { type IssueListing, useListingRead } from "../project/issues-table-data";
import { runningIssueStatuses } from "../project/issues-table-model";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { useKeymapScope } from "../shell/keymap";
import { NewPriority, newPriorityActionIn } from "./NewPriority";
import { PriorityIssuesTable, preloadPriorityIssuesTable } from "./PriorityIssuesTable";
import { BACKLOG_STATUSES, usePriorityTitles } from "./priorities-model";

const PrioritiesTable = lazy(() =>
  importWhenOnline(() => import("./PrioritiesTable")).then((module) => ({
    default: module.PrioritiesTable,
  }))
);

type PrioritiesTab = "order" | "none" | "backlog";
const TAB_PARAM = "tab";
const TABS_ID = "priorities";

const NO_PRIORITY: IssueListing = { advances: "none", statuses: runningIssueStatuses };
const BACKLOG: IssueListing = {
  advances: "any",
  own: true,
  statuses: BACKLOG_STATUSES,
  moved: true,
};

const FAULT_OPENS = ["key", "title", "status", "claim", "updated", "project"] as const;

const FAULT_WIDTHS = {
  key: { fit: true },
  project: { fit: true },
  status: { fit: true },
  updated: { fit: true },
} as const;

const FAULT_PINS = ["select", "key", "title"] as const;

const NO_PRIORITY_LAYOUT = {
  key: "priorities-no-priority",
  opens: FAULT_OPENS,
  pins: FAULT_PINS,
  widths: {
    ...FAULT_WIDTHS,
    claim: { leaves: 260, min: 107, size: 208 },
  },
  wrapTitles: true,
} as const;
const BACKLOG_LAYOUT = {
  key: "priorities-parked",
  opens: [...FAULT_OPENS.filter((id) => id !== "updated"), "advances", "moved"],
  pins: FAULT_PINS,
  widths: {
    ...FAULT_WIDTHS,
    claim: { leaves: 200, min: 107, size: 132 },
    advances: { fit: true, leaves: 200, most: 160 },
    moved: { fit: true, most: 96 },
  },
  wrapTitles: true,
} as const;

const TAB_LABELS: Record<PrioritiesTab, string> = {
  order: "Priorities",
  none: "Active under no priority",
  backlog: "Priority work in backlog or icebox",
};

const isTab = (value: string): value is PrioritiesTab => Object.hasOwn(TAB_LABELS, value);

function FaultTable(
  props: Omit<ComponentProps<typeof PriorityIssuesTable>, "openRead">
): ReactNode {
  const openRead = useListingRead(props.listing, true);
  return (
    <Suspense fallback={<LoadingSkeleton label="Loading issues" />}>
      <PriorityIssuesTable {...props} openRead={openRead} />
    </Suspense>
  );
}

export function PrioritiesPage(): ReactNode {
  const priorities = useQuery(prioritiesQuery());
  const params = useAddressParams();
  const update = useAddressUpdate();
  const address = usePageAddress();
  const navigate = useAddressNavigate();
  const asked = params.get(TAB_PARAM);
  const tab: PrioritiesTab = asked !== null && isTab(asked) ? asked : "order";
  const unknownTab = asked !== null && asked !== tab;
  useEffect(() => {
    if (unknownTab)
      update((changed) => {
        changed.delete(TAB_PARAM);
        return changed;
      });
  }, [unknownTab, update]);
  useEffect(() => {
    if (tab !== "order" && priorities.isPending) preloadPriorityIssuesTable();
  }, [tab, priorities.isPending]);
  useKeymapScope("project");
  const titles = usePriorityTitles(priorities.data?.priorities);
  const replaced = useErrorReplaces(prioritiesQuery().queryKey);
  const canWrite = useIsHuman();
  const owedLandings = useRef(0);
  const landingDrops = useRef(0);
  const hasPriorities = (priorities.data?.priorities?.length ?? 0) > 0;
  const pendingLanding = useRef<AbortController | null>(null);
  const drawn = priorities.data !== undefined && !replaced(priorities);
  const cancelLanding = useCallback(() => {
    pendingLanding.current?.abort();
    pendingLanding.current = null;
  }, []);
  useLayoutEffect(() => {
    if (tab !== "order" || !drawn || !hasPriorities || !canWrite) {
      cancelLanding();
      return;
    }
    const landing = pendingLanding.current;
    if (landing === null) return;
    const options = { capture: true, signal: landing.signal };
    document.addEventListener("focusin", cancelLanding, options);
    document.addEventListener("keydown", cancelLanding, options);
    document.addEventListener("pointerdown", cancelLanding, options);
    return cancelLanding;
  }, [tab, drawn, hasPriorities, canWrite, cancelLanding]);
  const onOrderReady = useCallback(
    (table: HTMLElement) => {
      if (pendingLanding.current === null) return;
      cancelLanding();
      if (!focusLost()) return;
      const opener = newPriorityActionIn(table);
      if (opener !== null && landWhole(opener)) armBarFor(opener);
    },
    [cancelLanding]
  );
  if (priorities.isPending) return <LoadingSkeleton label="Loading priorities" />;
  if (replaced(priorities))
    return (
      <QueryError
        error={priorities.error}
        message="Could not load the priorities."
        onRetry={() => void priorities.refetch()}
        retrying={priorities.isFetching}
      />
    );
  const body = priorities.data;
  const rows = body.priorities ?? [];
  const panel = (id: PrioritiesTab, content: ReactNode) => (
    <div
      aria-labelledby={tabButtonId(TABS_ID, id)}
      className="mt-3"
      hidden={tab !== id}
      id={`${TABS_ID}-${id}-panel`}
      role="tabpanel"
    >
      {tab === id ? content : null}
    </div>
  );
  return (
    <section>
      <header className="flex flex-wrap items-center gap-2 md:min-h-12 md:flex-nowrap">
        <h1 className={`shrink-0 text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Priorities
        </h1>
        <div className="min-w-0 max-w-full">
          <Tabs
            activeTab={tab}
            ariaLabel="Priorities page"
            compact
            idPrefix={TABS_ID}
            onSelect={(next) => {
              if (next !== tab)
                navigate(addressWithParam(address, TAB_PARAM, next), { replace: false });
            }}
            tabs={[
              { id: "order", label: TAB_LABELS.order, count: rows.length },
              { id: "none", label: TAB_LABELS.none, count: body.work_under_no_priority.count },
              { id: "backlog", label: TAB_LABELS.backlog, count: body.priority_work_parked.count },
            ]}
          />
        </div>
      </header>
      <RefreshFailed className="mt-3" reads={[priorities]} what="the priorities" />
      {panel(
        "order",
        rows.length === 0 ? (
          <EmptyState
            action={
              canWrite ? (
                <div className="flex flex-wrap items-center justify-center gap-2">
                  <NewPriority
                    onAdd={(landed) => {
                      owedLandings.current += 1;
                      const since = landingDrops.current;
                      void landed.then((took) => {
                        if (!took && landingDrops.current === since) owedLandings.current -= 1;
                      });
                    }}
                    onGone={(heldFocus) => {
                      if (heldFocus && owedLandings.current > 0) {
                        pendingLanding.current = new AbortController();
                      }
                      owedLandings.current = 0;
                      landingDrops.current += 1;
                    }}
                  />
                </div>
              ) : undefined
            }
            label="Priorities empty state"
            message={body.empty ?? "No priority has been written yet."}
          />
        ) : (
          <Suspense fallback={<LoadingSkeleton label="Loading priorities" />}>
            <PrioritiesTable onReady={onOrderReady} rows={rows} />
          </Suspense>
        )
      )}
      {panel(
        "none",
        <FaultTable
          empty="No issue is in flight under no priority."
          label={TAB_LABELS.none}
          layout={NO_PRIORITY_LAYOUT}
          listing={NO_PRIORITY}
          stateKey="n"
        />
      )}
      {panel(
        "backlog",
        <FaultTable
          empty="No priority work is in backlog or icebox."
          label={TAB_LABELS.backlog}
          layout={BACKLOG_LAYOUT}
          listing={BACKLOG}
          priorityTitles={titles}
          stateKey="k"
        />
      )}
    </section>
  );
}
