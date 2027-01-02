import type { PriorityRow } from "@legion/contracts/dispatch-api-v2";
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { DataTable } from "../../components/DataTable";
import { ListTableGroup, useListTable } from "../../components/ListTable";
import { TableToolbar } from "../../components/TableToolbar";
import { NOTHING_KEPT, usedOn } from "./field-arrival";
import { ChangedMeanwhile } from "./InPlaceField";
import { NewPriorityForm, newPriorityActionIn, useNewPriority } from "./NewPriority";
import { PRIORITIES, PriorityRowActionsContext } from "./priorities-columns";
import { buildPriorityItems, type PriorityItem, rankMove } from "./priorities-model";
import { TableBodyRow } from "./priority-table-rows";
import type { EditedText } from "./priority-write-kinds";
import { textWriteLabel, usePriorityWrites } from "./priority-writes";

const NONE_DRAWN: readonly string[] = [];
const ROW_TEXTS: readonly EditedText[] = ["description"];

export function PrioritiesTable({
  onReady,
  rows,
}: {
  onReady: (table: HTMLElement) => void;
  rows: readonly PriorityRow[];
}): ReactNode {
  const [openId, setOpenId] = useState<string>();
  const [dragging, setDragging] = useState<string>();
  const section = useRef<HTMLElement>(null);
  useEffect(() => {
    if (section.current !== null) onReady(section.current);
  }, [onReady]);
  const newPriority = useNewPriority({ opener: () => newPriorityActionIn(section.current) });
  const items = useMemo(() => buildPriorityItems(rows), [rows]);
  const order = useMemo(() => items.map((item) => item.priority.id), [items]);
  const { compact, filterCounts, layout, model, openFilter, setOpenFilter } = useListTable(
    PRIORITIES,
    items
  );
  const { table } = model;
  const { grouping, sorting } = table.getState();
  const canReorder =
    grouping.length === 0 &&
    sorting.length === 1 &&
    sorting[0]?.id === "order" &&
    sorting[0]?.desc === false;

  const onDragEnd = useCallback(() => setDragging(undefined), []);
  const onOpen = useCallback(
    (item: PriorityItem) =>
      setOpenId((was) => (was === item.priority.id ? undefined : item.priority.id)),
    []
  );
  const drawnKey = model.displayRows
    .filter(({ row }) => !row.getIsGrouped())
    .map(({ row }) => row.original.priority.id)
    .join("\n");
  const drawn = useMemo(() => (drawnKey === "" ? NONE_DRAWN : drawnKey.split("\n")), [drawnKey]);
  const { canWrite, describe, keep, keeping, kept, keptMadeOn, patch } = usePriorityWrites(
    drawn,
    ROW_TEXTS
  );

  const move = useCallback(
    (item: PriorityItem, onto: string) => {
      const rank = rankMove(order, item.priority.id, onto);
      if (rank === undefined) return;
      patch.mutate({
        id: item.priority.id,
        input: { rank },
        label: `Move the priority “${item.priority.title}” in the order`,
      });
    },
    [order, patch.mutate]
  );
  const onDescribe = useCallback(
    (item: PriorityItem, description: string, from: string, on: string) =>
      describe(
        item.priority.id,
        description,
        from,
        on,
        textWriteLabel("description", item.priority.title, description)
      ),
    [describe]
  );
  const onMove = useCallback(
    (item: PriorityItem, by: -1 | 1) => {
      const onto = order[order.indexOf(item.priority.id) + by];
      if (onto !== undefined) move(item, onto);
    },
    [move, order]
  );
  const keptDescription = useCallback(
    (id: string, held: string) => kept(id, "description", held),
    [kept]
  );
  const keepDescription = useCallback(
    (id: string, texts: readonly string[]) => keep(id, "description", texts),
    [keep]
  );
  const descriptionMadeOn = useCallback(
    (id: string, text: string) => keptMadeOn(id, "description", text),
    [keptMadeOn]
  );
  const actions = useMemo(
    () => ({
      canReorder,
      canWrite,
      compact,
      dragging,
      kept: keptDescription,
      keptMadeOn: descriptionMadeOn,
      onDragEnd,
      onDragStart: setDragging,
      onDescribe,
      onKeep: keepDescription,
      onMove,
      onOpen,
      openId,
    }),
    [
      canReorder,
      canWrite,
      compact,
      descriptionMadeOn,
      dragging,
      keepDescription,
      keptDescription,
      onDescribe,
      onDragEnd,
      onMove,
      onOpen,
      openId,
    ]
  );
  const undrawn = keeping.flatMap(({ id }) => {
    const item = drawn.includes(id) ? undefined : items.find((one) => one.priority.id === id);
    if (item === undefined) return [];
    const mine = keptDescription(id, item.priority.description);
    return mine.length === 0 ? [] : [{ item, mine }];
  });

  return (
    <section aria-label="Priorities" className="space-y-3" ref={section}>
      <div className="space-y-3" ref={layout.attachAbove}>
        <TableToolbar
          actions={newPriority.action === undefined ? undefined : [newPriority.action]}
          columnsMenu={!compact}
          searchLabel="Search priorities"
          table={table}
        />
        {}
        {newPriority.form === undefined ? null : <NewPriorityForm {...newPriority.form} />}
        {undrawn.map(({ item, mine }) => (
          <ChangedMeanwhile
            key={item.priority.id}
            label={`Description of ${item.order}`}
            mine={mine}
            onKeepTheirs={() => keepDescription(item.priority.id, NOTHING_KEPT)}
            onUse={(text) => {
              const { description, id } = item.priority;
              const known = usedOn(text, mine, (one) => descriptionMadeOn(id, one));
              keepDescription(id, NOTHING_KEPT);
              void onDescribe(item, text, description, known ?? description);
            }}
          />
        ))}
      </div>

      <PriorityRowActionsContext.Provider value={actions}>
        <DataTable
          empty="No priorities match these filters."
          filterCounts={filterCounts}
          fitRows
          label="Priorities table"
          model={model}
          noun={PRIORITIES.noun}
          pager={PRIORITIES.pager}
          onOpenFilterChange={setOpenFilter}
          openFilter={openFilter}
          scrollTestId="priorities-table-scroll"
          size="compact"
          sortOnlyOnPhone="order"
        >
          {({ group, index, measure, row }) =>
            row === undefined ? (
              <ListTableGroup
                columns={table.getVisibleLeafColumns().length}
                group={group}
                index={index}
                measure={measure}
                noun={PRIORITIES.noun}
                width={layout.boxWidth}
              />
            ) : (
              <TableBodyRow
                dragging={dragging}
                index={index}
                measure={measure}
                onDrop={(onto) => {
                  const item = items.find((candidate) => candidate.priority.id === dragging);
                  setDragging(undefined);
                  if (item !== undefined) move(item, onto);
                }}
                label={`${row.original.order} ${row.original.priority.title}`}
                row={row}
              />
            )
          }
        </DataTable>
      </PriorityRowActionsContext.Provider>
    </section>
  );
}
