import type { OpenBlocker, OpenPage } from "@legion/contracts/dispatch-api-v2";
import { DisclosureButton } from "@legion/design/ui";
import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import { TruncatedText } from "../../components/TruncatedText";
import { inlineWarningText, surfaceMutedHoverBg, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { dayWords } from "../activity-shell/activity-words";
import { buildIssuePath } from "../refs/page-routes";
import { itemsOf, type OpenItem, SUB_ROWS_UP_TO, sectionsOf } from "./open-groups";
import {
  earlierWords,
  emptyRunWords,
  GROUP_LABELS,
  GROUP_TONES,
  type Group,
  groupCountWords,
  notStartedWords,
  shortTitle,
  statusWords,
  type Tone,
} from "./open-words";

export const TONE_TEXT: Readonly<Record<Tone, string>> = {
  bad: `font-semibold ${dangerText}`,
  plain: textSecondaryOnCanvas,
  still: `font-semibold ${inlineWarningText}`,
  work: textPrimaryOnCanvas,
};

const ROW =
  "grid grid-cols-1 items-center gap-x-3 border-t px-3 py-2 " +
  "@min-[40rem]/activity:h-8 @min-[40rem]/activity:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] " +
  `@min-[40rem]/activity:py-0 ${surfaceMutedHoverBg}`;

const KEY = `shrink-0 font-mono text-xs hover:underline ${textSecondaryOnCanvas}`;

function Label({
  issue,
  sub = false,
  title,
}: {
  readonly issue: string;
  readonly sub?: boolean;
  readonly title: string;
}): ReactNode {
  return (
    <span
      className={`flex min-w-0 items-baseline gap-2 whitespace-nowrap ${sub ? `pl-6 ${textMutedOnCanvas}` : ""}`}
    >
      <Link className={KEY} to={buildIssuePath({ key: issue, kind: "issue" })}>
        {issue}
      </Link>
      <span className="truncate text-sm">{shortTitle(title)}</span>
    </span>
  );
}

function Row({ item }: { readonly item: OpenItem }): ReactNode {
  return (
    <li
      className={`${ROW} ${borderDefault}`}
      title={[item.title, ...item.open.questions.map((question) => `? ${question}`)].join("\n")}
    >
      <Label issue={item.key} title={item.title} />
      <span className={`truncate text-xs ${TONE_TEXT[item.open.tone]}`} title={item.open.words}>
        {item.open.words}
      </span>
    </li>
  );
}

function SubRow({ blocker }: { readonly blocker: OpenBlocker }): ReactNode {
  return (
    <li className={`${ROW} ${borderDefault}`} title={blocker.title}>
      <Label issue={blocker.key} sub title={blocker.title} />
      <span className={`truncate pl-6 text-xs @min-[40rem]/activity:pl-0 ${textSecondaryOnCanvas}`}>
        {statusWords(blocker.status)}
      </span>
    </li>
  );
}

function GroupHead({ count, group }: { readonly count: number; readonly group: Group }): ReactNode {
  const tone = GROUP_TONES[group];
  return (
    <h2
      className={`flex items-baseline gap-2 border-t px-3 pt-3 pb-1 text-sm font-semibold ${borderDefault} ${tone === "plain" ? "" : TONE_TEXT[tone]}`}
    >
      {GROUP_LABELS[group]}
      <span className={`font-medium ${textMutedOnCanvas}`}>{groupCountWords(group, count)}</span>
    </h2>
  );
}

function GroupRows({
  group,
  items,
}: {
  readonly group: Group;
  readonly items: readonly OpenItem[];
}): ReactNode {
  const subRows = group === "blocked" && items.length <= SUB_ROWS_UP_TO;
  return (
    <section aria-label={GROUP_LABELS[group]}>
      <GroupHead count={items.length} group={group} />
      <ul>
        {items.flatMap((item) => [
          <Row item={item} key={item.key} />,
          ...(subRows
            ? item.open.blockers.map((blocker) => (
                <SubRow blocker={blocker} key={`${item.key} ${blocker.key}`} />
              ))
            : []),
        ])}
      </ul>
    </section>
  );
}

function Fold({
  children,
  count,
  rest,
}: {
  readonly children: ReactNode;
  readonly count: string;
  readonly rest: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <section aria-label={count} className={`border-t ${borderDefault}`}>
      <div className={`px-3 py-1 text-sm ${textSecondaryOnCanvas}`}>
        <DisclosureButton dense onClick={() => setOpen(!open)} open={open}>
          <TruncatedText title={rest === "" ? count : `${count} · ${rest}`}>
            <span className={`font-semibold ${textPrimaryOnCanvas}`}>{count}</span>
            {rest === "" ? null : ` · ${rest}`}
          </TruncatedText>
        </DisclosureButton>
      </div>
      {open ? <ul>{children}</ul> : null}
    </section>
  );
}

export function OpenGroups({
  from,
  items,
  page,
}: {
  readonly from: string;
  readonly items: readonly OpenItem[];
  readonly page: OpenPage;
}): ReactNode {
  const notStarted = itemsOf(items, "not_started");
  const finished = itemsOf(items, "finished");
  return (
    <div className="[&>:first-child]:border-t-0">
      {sectionsOf(items).map((section) =>
        section.kind === "none" ? (
          <p
            className={`border-t px-3 py-2 text-sm font-medium ${borderDefault} ${textMutedOnCanvas}`}
            key={section.groups.join(" ")}
          >
            {emptyRunWords(section.groups, page)}
          </p>
        ) : (
          <GroupRows group={section.group} items={section.items} key={section.group} />
        )
      )}
      {notStarted.length === 0 ? null : (
        <Fold count={`${page.counts.not_started} not started`} rest={notStartedWords(page)}>
          {notStarted.map((item) => (
            <Row item={item} key={item.key} />
          ))}
        </Fold>
      )}
      {finished.length === 0 ? null : (
        <Fold
          count={`${page.counts.finished} finished since ${dayWords(from)}`}
          rest={earlierWords(page)}
        >
          {finished.map((item) => (
            <Row item={item} key={item.key} />
          ))}
        </Fold>
      )}
      {page.notes.length === 0 ? null : (
        <p className={`border-t px-3 py-2 text-xs ${borderDefault} ${textMutedOnCanvas}`}>
          {page.notes.join(" · ")}
        </p>
      )}
    </div>
  );
}
