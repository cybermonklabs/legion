import type { ReactNode } from "react";

import { firstLineIn, type TreeRow } from "../assemble";
import { checkFields, fieldLabel } from "../check-fields";
import { verificationEntries } from "./tree-views";
import {
  Change,
  Empty,
  Item,
  PAIR,
  PAIR_SECOND,
  useView,
  WaitLine,
  WaitMark,
  Words,
} from "./view-parts";
import { VIEW_WORDS } from "./view-words";

const USUAL_WHEN = "before_merge";

const HOW: readonly string[] = ["surface", "run"];

function whenOf(row: TreeRow): string | undefined {
  if (row.node.attributes.when?.trim() === USUAL_WHEN) return undefined;
  return checkFields(row.node.attributes).find((field) => field.name === "when")?.value;
}

function CheckWords({
  row,
  also = [],
}: {
  readonly row: TreeRow;
  readonly also?: readonly string[];
}): ReactNode {
  const fields = checkFields(row.node.attributes);
  const fails = fields.find((field) => field.name === "negative_control");
  return (
    <>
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
        .filter((field) => HOW.includes(field.name) || also.includes(field.name))
        .map((field) => (
          <CheckField key={field.name} label={field.label} name={field.name} words={field.value} />
        ))}
    </>
  );
}

function CheckField({
  name,
  label,
  words,
}: {
  readonly name: string;
  readonly label: string;
  readonly words: string;
}): ReactNode {
  return (
    <div className="mt-1 text-xs text-page-muted" data-view-field={name}>
      <span className="font-semibold text-page-quiet">{label}</span>{" "}
      <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">{words}</span>
    </div>
  );
}

function Check({ id }: { readonly id: string }): ReactNode {
  const { tree } = useView();
  const row = tree.rows.get(id);
  if (row === undefined) return null;
  const when = whenOf(row);
  return (
    <>
      <Item data-view-check={id} row={row}>
        <CheckWords row={row} />
        {when === undefined && row.state !== "proposed" ? null : (
          <div className="mt-1 text-xs">
            {when === undefined ? null : (
              <span className="text-page-muted" data-view-runs="">
                {VIEW_WORDS.runs(when)}
              </span>
            )}
            {when !== undefined && row.state === "proposed" ? " · " : null}
            <WaitMark row={row} />
          </div>
        )}
      </Item>
      <CheckChange id={id} />
    </>
  );
}

function CheckChange({ id }: { readonly id: string }): ReactNode {
  return <Change id={id}>{(row) => <CheckChanged row={row} />}</Change>;
}

const SHOWN_APART: readonly string[] = ["negative_control", "when"];

function CheckChanged({ row }: { readonly row: TreeRow }): ReactNode {
  const { tree } = useView();
  const { accepted, attributes, serves = [] } = row.node;
  const was = tree.rows.get(row.id);
  const servedBefore = accepted?.serves ?? [];
  const when = whenOf(row);
  return (
    <>
      <CheckWords
        also={Object.keys(attributes).filter(
          (name) => !SHOWN_APART.includes(name) && attributes[name] !== accepted?.attributes[name]
        )}
        row={row}
      />
      {serves.length === servedBefore.length &&
      serves.every((each) => servedBefore.includes(each)) ? null : (
        <CheckField
          label={fieldLabel("serves")}
          name="serves"
          words={serves
            .map((address) => {
              const served = tree.rows.get(tree.byAddress.get(address) ?? "");
              return served === undefined ? address : firstLineIn(tree, served.text);
            })
            .join("\n")}
        />
      )}
      {when === undefined || (was !== undefined && when === whenOf(was)) ? null : (
        <div className="mt-1 text-xs text-page-muted" data-view-runs="">
          {VIEW_WORDS.runs(when)}
        </div>
      )}
    </>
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
  const { newest, tree } = useView();
  const entries = verificationEntries(tree, newest);
  if (entries.length === 0) return <Empty words={VIEW_WORDS.noRequirements} />;
  return entries.map((entry) => {
    const row = tree.rows.get(entry.requirement);
    if (row === undefined) return null;
    return (
      <div className={PAIR} data-view-requirement={row.id} key={row.id}>
        <div className="flex min-w-0 flex-col gap-3">
          <Item row={row}>
            <Words row={row} tone="text-page-muted" />
            <WaitLine row={row} />
          </Item>
          <Change id={row.id}>{(change) => <Words row={change} tone="text-page-muted" />}</Change>
        </div>
        <div className={PAIR_SECOND}>
          {entry.checks.length === 0 && entry.proposed.length === 0 ? <NoCheck /> : null}
          {entry.checks.map((check) => (
            <Check id={check} key={check} />
          ))}
          {entry.proposed.map((check) => (
            <CheckChange id={check} key={check} />
          ))}
        </div>
      </div>
    );
  });
}
