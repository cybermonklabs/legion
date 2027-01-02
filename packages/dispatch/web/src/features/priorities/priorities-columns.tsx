import { DragHandle, IconButton } from "@legion/design/ui";
import { createContext, Fragment, type ReactNode, useContext, useMemo } from "react";
import { Link } from "react-router-dom";
import { listTable } from "../../components/ListTable";
import { Timestamp } from "../../components/list/age";
import { ALL_ROWS } from "../../components/page-sizes";
import type { DrawnColumn } from "../../components/table-columns";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { PlainText } from "../refs/plain-text";
import { WHOLE_TEXT } from "../refs/task-comments";
import { plainReferenceNames } from "./description-titles";
import type { WriteAnswer } from "./field-arrival";
import { PriorityDescription } from "./PriorityDescription";
import {
  matchesPrioritySearch,
  NEVER_MOVED,
  PRIORITY_ADDRESS,
  PRIORITY_COLUMNS,
  type PriorityColumnId,
  type PriorityItem,
} from "./priorities-model";
import { priorityPath } from "./priority-routes";

export interface PriorityRowActions {
  readonly canWrite: boolean;
  readonly canReorder: boolean;
  readonly openId: string | undefined;
  readonly onOpen: (item: PriorityItem) => void;
  readonly onDescribe: (
    item: PriorityItem,
    description: string,
    from: string,
    on: string
  ) => Promise<WriteAnswer>;
  readonly kept: (id: string, held: string) => readonly string[];
  readonly keptMadeOn: (id: string, text: string) => string | undefined;
  readonly onKeep: (id: string, texts: readonly string[]) => void;
  readonly dragging: string | undefined;
  readonly onDragStart: (id: string) => void;
  readonly onDragEnd: () => void;
  readonly onMove: (item: PriorityItem, by: -1 | 1) => void;
  readonly compact: boolean;
}

export const PriorityRowActionsContext = createContext<PriorityRowActions | null>(null);

function useRowActions(): PriorityRowActions {
  const actions = useContext(PriorityRowActionsContext);
  if (actions === null) throw new Error("a cell of the priorities table is drawn outside it");
  return actions;
}

function OrderCell({ item }: { item: PriorityItem }) {
  const actions = useRowActions();
  const open = actions.openId === item.priority.id;
  return (
    <div className="flex flex-col items-start gap-1 xl:any-pointer-coarse:gap-4">
      {actions.canWrite && actions.canReorder ? (
        <DragHandle
          label={`Move ${item.order} ${item.priority.title}: drag it, or press the up and down arrows`}
          onDragEnd={actions.onDragEnd}
          onDragStart={(event) => {
            event.dataTransfer.setData("text/plain", item.priority.id);
            event.dataTransfer.effectAllowed = "move";
            actions.onDragStart(item.priority.id);
          }}
          onKeyDown={(event) => {
            if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
            event.preventDefault();
            actions.onMove(item, event.key === "ArrowUp" ? -1 : 1);
          }}
        >
          {item.order}
        </DragHandle>
      ) : (
        <span className={`font-semibold tabular-nums ${textSecondaryOnCanvas}`}>{item.order}</span>
      )}
      <span className="-ml-1 flex not-any-pointer-coarse:-my-1 xl:any-pointer-coarse:ml-0">
        <IconButton
          aria-expanded={open}
          icon={open ? "triangle-down" : "triangle-right"}
          label={`${open ? "Close" : "Open"} ${item.order} ${item.priority.title}`}
          onClick={() => actions.onOpen(item)}
        />
      </span>
    </div>
  );
}

const EXCERPT_MAX = 400;

const PHONE_COUNTS = (
  [
    ["in-flight", "inFlight"],
    ["waiting", "waiting"],
    ["backlog", "backlog"],
  ] as const
).map(([column, field]) => ({
  column,
  field,
  header: PRIORITY_COLUMNS.find(({ id }) => id === column)?.header,
}));

function TitleCell({ item }: { item: PriorityItem }) {
  const actions = useRowActions();
  const open = actions.openId === item.priority.id;
  const {
    description,
    description_references: references,
    description_tree: descriptionTree,
    description_tree_exact: descriptionTreeExact,
    id,
    title,
  } = item.priority;
  const keptDescription = actions.kept(id, description);
  const names = useMemo(() => plainReferenceNames(references), [references]);
  const whole = open || keptDescription.length > 0;
  return (
    <div className="min-w-0 space-y-1">
      {}
      <Link
        className={`flex w-full min-w-0 ${linkText} ${linkHoverText}`}
        data-priority-link
        to={priorityPath(item.priority.id)}
      >
        <span className={`min-w-0 flex-1 break-words ${textPrimaryOnCanvas}`}>{title}</span>
      </Link>
      {whole ? (
        <PriorityDescription
          canWrite={actions.canWrite}
          description={description}
          descriptionTree={descriptionTree}
          descriptionTreeExact={descriptionTreeExact}
          kept={keptDescription}
          keptMadeOn={(text) => actions.keptMadeOn(id, text)}
          label={`Description of ${item.order}`}
          onKeptChange={(texts) => actions.onKeep(id, texts)}
          onSave={(next, from, on) => actions.onDescribe(item, next, from, on)}
          references={references}
        />
      ) : description === "" ? null : (
        <PlainText
          taskComments={WHOLE_TEXT}
          markdown={description}
          max={EXCERPT_MAX}
          names={names}
          surface="priority-description"
          tree={descriptionTree}
        >
          {(excerpt, label) =>
            excerpt === undefined || excerpt === "" ? null : (
              <p className={`line-clamp-2 break-words text-xs ${textMutedOnCanvas}`} title={label}>
                {excerpt}
              </p>
            )
          }
        </PlainText>
      )}
      {actions.compact ? <PhoneLine item={item} /> : null}
    </div>
  );
}

function PhoneLine({ item }: { item: PriorityItem }) {
  const owner = item.priority.owner.trim();
  const parts = [
    ...(owner === "" ? [] : [<span key="owner">{owner}</span>]),
    ...PHONE_COUNTS.map(({ column, field, header }) => (
      <span className={`whitespace-nowrap ${countTone(item[field])}`} key={column}>
        {`${header} ${item[field]}`}
      </span>
    )),
    <span className="whitespace-nowrap" key="newest">
      <NewestEvent at={item.newest} />
    </span>,
  ];
  return (
    <p className={`break-words text-xs ${textSecondaryOnCanvas}`}>
      {parts.map((part, at) => (
        <Fragment key={part.key}>
          {at === 0 ? null : " · "}
          {part}
        </Fragment>
      ))}
    </p>
  );
}

function NewestEvent({ at }: { at: string | null }) {
  return at === null ? (
    <span className={`text-xs ${textMutedOnCanvas}`}>{NEVER_MOVED}</span>
  ) : (
    <Timestamp at={at} className={`text-xs ${textMutedOnCanvas}`} />
  );
}

function OwnerCell({ owner }: { owner: string }) {
  return <span className={`block break-words ${textSecondaryOnCanvas}`}>{owner}</span>;
}

const countTone = (value: number): string => `tabular-nums ${value === 0 ? textMutedOnCanvas : ""}`;

const countCell = (value: number): ReactNode => (
  <span className={`block text-right ${countTone(value)}`}>{value}</span>
);

const PRIORITY_CELLS: Readonly<
  Record<PriorityColumnId, Pick<DrawnColumn<PriorityItem>, "by" | "cell">>
> = {
  order: { by: (item) => item.place, cell: ({ row }) => <OrderCell item={row.original} /> },
  title: {
    by: (item) => item.priority.title,
    cell: ({ row }) => <TitleCell item={row.original} />,
  },
  owner: {
    by: (item) => item.priority.owner,
    cell: ({ row }) => <OwnerCell owner={row.original.priority.owner} />,
  },
  "in-flight": { by: (item) => item.inFlight, cell: ({ row }) => countCell(row.original.inFlight) },
  waiting: { by: (item) => item.waiting, cell: ({ row }) => countCell(row.original.waiting) },
  backlog: { by: (item) => item.backlog, cell: ({ row }) => countCell(row.original.backlog) },
  closed: { by: (item) => item.closed, cell: ({ row }) => countCell(row.original.closed) },
  newest: {
    by: (item) => item.newest ?? "",
    cell: ({ row }) => <NewestEvent at={row.original.newest} />,
  },
};

export const PRIORITIES = listTable<PriorityItem>({
  address: PRIORITY_ADDRESS,
  allRows: ALL_ROWS,
  columns: PRIORITY_COLUMNS.map((column) => ({ ...column, ...PRIORITY_CELLS[column.id] })),
  fills: "title",
  getRowId: (item) => item.priority.id,
  id: "priorities",
  many: "priorities",
  matches: matchesPrioritySearch,
  one: "priority",
});
