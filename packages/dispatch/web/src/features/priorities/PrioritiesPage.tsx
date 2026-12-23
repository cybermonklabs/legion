import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef } from "react";
import { prioritiesQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { focusLost, landWhole } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { armBarFor } from "../../components/narrow-bar";
import { QueryError } from "../../components/QueryError";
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
import { IssuesTable } from "../project/IssuesTable";
import type { IssueListing } from "../project/issues-table-data";
import { runningIssueStatuses } from "../project/issues-table-model";
import { useKeymapScope } from "../shell/keymap";
import { NewPriority, newPriorityActionIn } from "./NewPriority";
import { PrioritiesTable } from "./PrioritiesTable";
import { BACKLOG_STATUSES, usePriorityTitles } from "./priorities-model";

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
  useKeymapScope("project");
  const titles = usePriorityTitles(priorities.data?.priorities);
  const canWrite = useIsHuman();
  // The landings the reader's own Adds of the first priority from the empty state still owe, one
  // share for each press (`owedLandings`). Add priority lands the focus on that state's New
  // priority (`NewPriority`), and the read that brings the priority takes the state away with
  // that button as the table takes its place.
  // Each press takes its own share back once its write ends without landing, as that press's own
  // promise says (`NewPriority`'s `onAdd`): Dispatch refused it with its verdict, which owes no
  // landing; or it ended leaving open whether it was made (the reader's Stop trying, a spent key,
  // or a refusal after an unanswered attempt), which owes the landing through the read that would
  // draw it, up to the press's bound from that end, and no longer. That promise settles for every
  // press, the newest or not, so a refusal of a later press leaves the share an earlier press
  // still owes.
  // The read that brings a priority ends every share as it takes the empty state away, and lands
  // on the order panel's New priority action, or More when the bar holds it there, with no
  // scroll of the engine's own (`landWhole`), only where a share was owed, the empty state's New
  // priority or its form held the focus as the state went (`NewPriority`'s `onGone`,
  // `emptyHeldFocus`), and the focus still stands where that going left it: on the body, or on
  // the button that has left the page (`focusLost`). So a click on a blank spot, or a Tab off the
  // page, which put the focus on the body before the state goes, a Tab or a Shift+Tab to another
  // control, which leave it there, and a click or a key that moves it between the commit that
  // takes the state away and this effect, are followed by no landing; a click or a Tab that keeps
  // the focus on the empty state's New priority or in its form is followed by the landing still.
  // Any other going of the empty state ends every share (`onGone`): a tab of the page chosen, Back
  // or Forward between its tabs, the read's error screen drawn in the page's place, whose Retry
  // then reads the priority with no share owed, and a reload or Back off the page, which takes
  // the page away with its plan, so the page drawn again owes none. In development React's
  // StrictMode runs the empty state's cleanup once more as the state is first drawn (`main.tsx`),
  // before any press, so that going ends no share.
  // Each end of every share, by that read or by any other going, is counted (`landingDrops`), so a
  // press whose write ends without landing after its share was ended takes nothing back: taken
  // back again, the count went below zero, so the next first Add owed no landing, or another
  // person's first priority was landed. With no share owed, a read of a priority no Add of this
  // reader's brought - another person's, one written in another browser tab, a live update -
  // moves nothing. The plan is the page's own, the one place that draws both the empty state and
  // the table, as the Board keeps a claim across each draw of a moved card (`IssueBoard`'s
  // `moveFocus`).
  const owedLandings = useRef(0);
  const landingDrops = useRef(0);
  const emptyHeldFocus = useRef(false);
  const orderPanel = useRef<HTMLDivElement>(null);
  const written = (priorities.data?.priorities?.length ?? 0) > 0;
  const writtenNow = useRef(written);
  writtenNow.current = written;
  // biome-ignore lint/correctness/useExhaustiveDependencies: `written` is the trigger, not a read; a change to false finds no share owed, since the change to true ended them all and the table's New priority adds none
  useEffect(() => {
    if (owedLandings.current === 0) return;
    owedLandings.current = 0;
    landingDrops.current += 1;
    if (!emptyHeldFocus.current || !focusLost()) return;
    const opener = newPriorityActionIn(orderPanel.current);
    if (opener !== null && landWhole(opener)) armBarFor(opener);
  }, [written]);
  if (priorities.isPending) return <LoadingSkeleton label="Loading priorities" />;
  if (priorities.isError)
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
      ref={id === "order" ? orderPanel : undefined}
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
                      emptyHeldFocus.current = heldFocus;
                      if (writtenNow.current) return;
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
          <PrioritiesTable rows={rows} />
        )
      )}
      {panel(
        "none",
        <IssuesTable
          empty="No issue is in flight under no priority."
          label={TAB_LABELS.none}
          layout={NO_PRIORITY_LAYOUT}
          listing={NO_PRIORITY}
          stateKey="n"
        />
      )}
      {panel(
        "backlog",
        <IssuesTable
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
