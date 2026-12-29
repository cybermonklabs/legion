import type { ReactNode } from "react";

import { checkFields } from "../check-fields";
import { verificationEntries } from "./tree-views";
import { Empty, Item, PAIR, PAIR_SECOND, useView, WaitLine, WaitMark, Words } from "./view-parts";
import { VIEW_WORDS } from "./view-words";

/** Most checks run before the merge, so a check says when it runs only when it runs at another time. */
const USUAL_WHEN = "before_merge";

/** How a check is run, which the outline shows too: where it looks and the command it runs. */
const HOW = ["surface", "run"] as const;

function Check({ id }: { readonly id: string }): ReactNode {
  const { tree } = useView();
  const row = tree.rows.get(id);
  if (row === undefined) return null;
  const fields = checkFields(row.node.attributes);
  const fails = fields.find((field) => field.name === "negative_control");
  const when =
    row.node.attributes.when?.trim() === USUAL_WHEN
      ? undefined
      : fields.find((field) => field.name === "when");
  return (
    <Item data-view-check={id} row={row}>
      <Words row={row} tone="text-page-ink" />
      <div className="mt-1 text-xs text-page-muted" data-view-fails="">
        <span className="font-semibold text-page-quiet">{VIEW_WORDS.failsWhen}</span>{" "}
        {fails === undefined ? (
          <span className="text-page-failed" data-view-no-fails="">
            {VIEW_WORDS.noFailsWhen}
          </span>
        ) : (
          <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{fails.value}</span>
        )}
      </div>
      {fields
        .filter((field) => (HOW as readonly string[]).includes(field.name))
        .map((field) => (
          <div
            className="mt-1 text-xs text-page-muted"
            data-view-field={field.name}
            key={field.name}
          >
            <span className="font-semibold text-page-quiet">{field.label}</span>{" "}
            <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{field.value}</span>
          </div>
        ))}
      {when === undefined && row.state !== "proposed" ? null : (
        <div className="mt-1 text-xs">
          {when === undefined ? null : (
            <span className="text-page-muted" data-view-runs="">
              {VIEW_WORDS.runs(when.value)}
            </span>
          )}
          {when !== undefined && row.state === "proposed" ? " · " : null}
          <WaitMark row={row} />
        </div>
      )}
    </Item>
  );
}

function NoCheck(): ReactNode {
  return (
    <div className="grid grid-cols-[20px_minmax(0,1fr)] gap-x-1">
      <span aria-hidden className="grid h-[22px] w-5 place-items-center">
        <span className="block size-[7px] rotate-45 rounded-xs border-2 border-page-bullet" />
      </span>
      <span className="text-sm leading-prose text-page-waiting-text" data-view-no-check="">
        {VIEW_WORDS.noCheck}
      </span>
    </div>
  );
}

export function VerificationView(): ReactNode {
  const { tree } = useView();
  const entries = verificationEntries(tree);
  if (entries.length === 0) return <Empty words={VIEW_WORDS.noRequirements} />;
  return entries.map((entry) => {
    const row = tree.rows.get(entry.requirement);
    if (row === undefined) return null;
    return (
      <div className={PAIR} data-view-requirement={row.id} key={row.id}>
        <Item row={row}>
          <Words row={row} tone="text-page-muted" />
          <WaitLine row={row} />
        </Item>
        <div className={PAIR_SECOND}>
          {entry.checks.length === 0 ? (
            <NoCheck />
          ) : (
            entry.checks.map((check) => <Check id={check} key={check} />)
          )}
        </div>
      </div>
    );
  });
}
