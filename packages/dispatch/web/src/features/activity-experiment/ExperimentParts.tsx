import type {
  ExperimentNumbers,
  RoleNumbers,
  ToolNumbers,
} from "@legion/contracts/dispatch-api-v2";
import { type ReactNode, useId } from "react";

import { experimentChart, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  BAND_WORDS,
  BANDS,
  type Band,
  bandsOf,
  GROUP_BANDS,
  GROUP_WORDS,
  GROUPS,
  type Group,
  groupsOf,
  type Split,
  totalOf,
} from "./experiment-figures";
import type { Line, Tone } from "./experiment-lines";
import {
  countWords,
  dollarWords,
  hourWords,
  reasonTitle,
  reasonWords,
  shareWords,
} from "./experiment-words";

const TONES: Readonly<Record<Tone, string>> = {
  bad: `font-semibold ${dangerText}`,
  bold: `font-semibold ${textPrimaryOnCanvas}`,
  muted: textMutedOnCanvas,
  plain: "",
};

export function LineText({ line }: { readonly line: Line }): ReactNode {
  return line.map((segment, index) => (
    <span
      className={TONES[segment.tone]}
      // biome-ignore lint/suspicious/noArrayIndexKey: a line's segments never move
      key={index}
      title={segment.title}
    >
      {segment.text}
    </span>
  ));
}

export function AnswerSection({
  children,
  label,
  line,
}: {
  readonly children?: ReactNode;
  readonly label: string;
  readonly line: Line;
}): ReactNode {
  const id = useId();
  return (
    <section
      aria-labelledby={id}
      className={`grid grid-cols-[7rem_minmax(0,1fr)] gap-x-3 gap-y-3 border-t px-3 py-3 first:border-t-0 ${borderDefault} max-[600px]:grid-cols-1`}
    >
      <h2 className={`m-0 text-sm font-semibold ${textPrimaryOnCanvas}`} id={id}>
        {label}
      </h2>
      <p className={`m-0 text-base leading-snug ${textSecondaryOnCanvas}`}>
        <LineText line={line} />
      </p>
      {children === undefined ? null : <div className="col-span-full min-w-0">{children}</div>}
    </section>
  );
}

export function Swatch({ band }: { readonly band: Band }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`inline-block h-2.5 w-2.5 shrink-0 rounded-[1px] ${experimentChart[band].swatch}`}
    />
  );
}

export function GroupLegend({ groups }: { readonly groups: readonly Group[] }): ReactNode {
  return (
    <ul
      className={`m-0 flex list-none flex-wrap gap-x-4 gap-y-1 p-0 text-xs ${textSecondaryOnCanvas}`}
    >
      {groups.map((group) => (
        <li className="flex items-center gap-1.5" key={group}>
          <Swatch band={GROUP_BANDS[group]} />
          {GROUP_WORDS[group]}
        </li>
      ))}
    </ul>
  );
}

export function usedGroups(splits: readonly Split<Group>[]): readonly Group[] {
  return GROUPS.filter((group) => splits.some((split) => split[group] > 0));
}

export function GroupBar({
  groups,
  label,
  scale,
}: {
  readonly groups: Split<Group>;
  readonly label: string;
  readonly scale: number;
}): ReactNode {
  const total = totalOf(groups);
  const width = scale > 0 ? (total / scale) * 100 : 0;
  return (
    <div aria-label={label} className="flex h-3 w-full" role="img">
      <div className="flex h-full" style={{ width: `${width}%` }}>
        {GROUPS.map((group) =>
          groups[group] > 0 ? (
            <span
              className={`h-full ${experimentChart[GROUP_BANDS[group]].swatch}`}
              key={group}
              style={{ width: `${(groups[group] / total) * 100}%` }}
            />
          ) : null
        )}
      </div>
    </div>
  );
}

export function BandBar({
  bands,
  label,
}: {
  readonly bands: Split<Band>;
  readonly label: string;
}): ReactNode {
  const total = totalOf(bands);
  return (
    <div aria-label={label} className="flex h-3.5 w-full" role="img">
      {BANDS.map((band) =>
        bands[band] > 0 ? (
          <span
            className={`h-full ${experimentChart[band].swatch}`}
            key={band}
            style={{ width: `${(bands[band] / total) * 100}%` }}
          />
        ) : null
      )}
    </div>
  );
}

function groupLabel(groups: Split<Group>): string {
  const total = totalOf(groups);
  return GROUPS.filter((group) => groups[group] > 0)
    .map(
      (group) =>
        `${GROUP_WORDS[group]} ${hourWords(groups[group])} h (${shareWords(groups[group], total)})`
    )
    .join(", ");
}

export function RoleRows({ roles }: { readonly roles: readonly RoleNumbers[] }): ReactNode {
  const splits = roles.map((role) => groupsOf(bandsOf(role.states)));
  const scale = Math.max(0, ...roles.map((role) => role.open_ms ?? 0));
  const hours = roles.reduce((sum, role) => sum + (role.open_ms ?? 0), 0);
  const sorted = roles
    .map((role, index) => ({ role, split: splits[index] ?? groupsOf(bandsOf(null)) }))
    .sort((a, b) => (b.role.open_ms ?? 0) - (a.role.open_ms ?? 0));
  return (
    <div className="flex flex-col gap-2">
      <div className={`flex justify-between text-xs ${textMutedOnCanvas}`}>
        <span>agent hours by role</span>
        <span>h · $</span>
      </div>
      <ul className="m-0 list-none p-0">
        {sorted.map(({ role, split }) => (
          <li
            className={`grid grid-cols-[7rem_minmax(0,1fr)_8rem] items-center gap-x-3 border-t py-1 ${borderDefault} max-[600px]:grid-cols-[5.5rem_minmax(0,1fr)_6.5rem]`}
            key={role.role}
          >
            <span className={`truncate text-sm ${textPrimaryOnCanvas}`}>{role.role}</span>
            <GroupBar groups={split} label={`${role.role}: ${groupLabel(split)}`} scale={scale} />
            <span className={`text-right text-xs leading-tight ${textSecondaryOnCanvas}`}>
              <span className={`block ${textMutedOnCanvas}`}>
                {`${shareWords(role.open_ms ?? 0, hours)} · ${countWords(role.sessions)} sessions`}
              </span>
              {`${hourWords(role.open_ms ?? 0)} h · `}
              {typeof role.usd === "number" ? (
                dollarWords(role.usd)
              ) : role.usd_unknown === null || role.usd_unknown === undefined ? (
                "—"
              ) : (
                <span title={reasonTitle(role.usd_unknown)}>
                  {typeof role.unpriced === "number" && role.unpriced > 0
                    ? "not priced"
                    : reasonWords(role.usd_unknown)}
                </span>
              )}
            </span>
          </li>
        ))}
      </ul>
      <GroupLegend groups={usedGroups(splits)} />
    </div>
  );
}

const PART_WORDS: Readonly<Record<string, string>> = {
  ci_wait: "CI",
  merge_queue_wait: "merge queue",
  person_wait: "waits on people",
};

export function TimeLostBlock({ numbers }: { readonly numbers: ExperimentNumbers }): ReactNode {
  const bands = bandsOf(numbers.states);
  const total = totalOf(bands);
  const unknownParts = numbers.parts_unknown.filter((part) => PART_WORDS[part.part] !== undefined);
  const reasons = new Set(unknownParts.map((part) => reasonWords(part)));
  return (
    <div className="flex flex-col gap-3">
      {total > 0 ? (
        <>
          <div className="grid grid-cols-[7rem_minmax(0,1fr)_6rem] items-center gap-x-3 max-[600px]:grid-cols-[5.5rem_minmax(0,1fr)_4.5rem]">
            <span className={`text-sm ${textPrimaryOnCanvas}`}>All agent time</span>
            <BandBar bands={bands} label={`All agent time, ${hourWords(total)} h`} />
            <span
              className={`text-right text-xs ${textSecondaryOnCanvas}`}
            >{`${hourWords(total)} h`}</span>
          </div>
          <ul
            className={`m-0 grid list-none grid-cols-2 gap-x-4 gap-y-1 p-0 text-xs ${textSecondaryOnCanvas} max-[600px]:grid-cols-1`}
          >
            {BANDS.filter((band) => bands[band] > 0).map((band) => (
              <li className="flex items-center gap-1.5" key={band}>
                <Swatch band={band} />
                <span>
                  {`${BAND_WORDS[band]} `}
                  <span
                    className={`font-semibold ${textPrimaryOnCanvas}`}
                  >{`${hourWords(bands[band])} h`}</span>
                  {` · ${shareWords(bands[band], total)}`}
                </span>
              </li>
            ))}
          </ul>
        </>
      ) : null}
      {unknownParts.length === 0 ? null : (
        <div className={`flex justify-between gap-3 border-t pt-2 text-sm ${borderDefault}`}>
          <span className={textPrimaryOnCanvas}>
            {unknownParts.map((part) => PART_WORDS[part.part]).join(", ")}
          </span>
          <span
            className={textMutedOnCanvas}
            title={unknownParts.map((part) => part.detail).join("; ")}
          >
            {[...reasons].join("; ")}
          </span>
        </div>
      )}
      <ToolRows numbers={numbers} />
    </div>
  );
}

export const TOOL_ROWS = 6;

export function ToolRows({ numbers }: { readonly numbers: ExperimentNumbers }): ReactNode {
  const tools: readonly ToolNumbers[] = [...numbers.tools]
    .sort((a, b) => b.ms - a.ms)
    .slice(0, TOOL_ROWS);
  const scale = Math.max(0, ...tools.map((tool) => tool.ms));
  return (
    <div className="flex flex-col gap-1">
      <p className={`m-0 text-xs ${textMutedOnCanvas}`}>
        <span className={`font-semibold ${textSecondaryOnCanvas}`}>tool calls ran for</span>
        {" · overlaps the time above"}
      </p>
      {numbers.tools_unknown === null || numbers.tools_unknown === undefined ? null : (
        <p
          className={`m-0 text-sm ${textMutedOnCanvas}`}
          title={reasonTitle(numbers.tools_unknown)}
        >
          {reasonWords(numbers.tools_unknown)}
        </p>
      )}
      {tools.length === 0 ? null : (
        <ul className="m-0 list-none p-0">
          {tools.map((tool) => (
            <li
              className={`grid grid-cols-[7rem_minmax(0,1fr)_6rem] items-center gap-x-3 border-t py-1 ${borderDefault} max-[600px]:grid-cols-[5.5rem_minmax(0,1fr)_5rem]`}
              key={tool.class}
            >
              <span className={`truncate text-sm ${textPrimaryOnCanvas}`} title={tool.class}>
                {tool.class}
              </span>
              <div className="h-2.5">
                <div
                  className={`h-full ${experimentChart.tools.swatch}`}
                  style={{ width: `${scale > 0 ? (tool.ms / scale) * 100 : 0}%` }}
                />
              </div>
              <span className={`text-right text-xs leading-tight ${textSecondaryOnCanvas}`}>
                <span
                  className={`block ${textMutedOnCanvas}`}
                >{`${countWords(tool.starts)} calls`}</span>
                {`${hourWords(tool.ms)} h`}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
