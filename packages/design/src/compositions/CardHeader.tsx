import { Kind } from "../forms/Kind";
import { Link } from "../forms/Link";
import { Person } from "../forms/Person";
import { Priority, Urgency } from "../forms/Priority";
import { Status } from "../forms/Status";
import { Time } from "../forms/Time";
import type { KindValue, PersonValue, PriorityValue, StatusValue, TimeValue } from "../forms/types";
import {
  type ActionValue,
  PlaceActions,
  PlaceStatusMessage,
  type StatusMessageValue,
} from "./places";

export const CARD_HEADER_PLACES = [
  "issue",
  "urgency",
  "kind",
  "who",
  "time",
  "status",
  "actions",
] as const;
export type CardHeaderPlace = (typeof CARD_HEADER_PLACES)[number];

export type CardHeaderIssue =
  | {
      readonly kind: "issue";
      readonly issueKey: string;
      readonly title: string;
      readonly href: string;
    }
  | {
      readonly kind: "item";
      readonly itemKind?: KindValue;
      readonly title: string;
      readonly href?: string;
    };

export type CardHeaderWho =
  | {
      readonly author: PersonValue;
      readonly beforeAuthor?: string;
      readonly afterAuthor?: string;
      readonly to?: readonly PersonValue[];
      readonly avatar?: boolean;
    }
  | { readonly words: string };

export interface CardHeaderStatus {
  readonly record?: StatusValue | StatusMessageValue;
  readonly wording?: StatusMessageValue;
  readonly write?: StatusMessageValue;
}

export interface CardHeaderProps {
  readonly issue?: CardHeaderIssue;
  readonly urgency?: PriorityValue;
  readonly kind?: KindValue;
  readonly who?: CardHeaderWho;
  readonly time?: TimeValue;
  readonly status?: CardHeaderStatus;
  readonly actions?: readonly ActionValue[];
}

function IssuePlace({ issue }: { readonly issue: CardHeaderIssue }) {
  const words = (
    <>
      {issue.kind === "issue" ? (
        <span className="shrink-0 whitespace-nowrap text-text-muted">{issue.issueKey}</span>
      ) : issue.itemKind === undefined ? null : (
        <Kind value={issue.itemKind} />
      )}{" "}
      <span className="min-w-0 truncate">{issue.title}</span>
    </>
  );
  const face = "flex h-9 min-w-0 items-center gap-1 text-sm font-medium text-text md:h-7";
  return issue.href === undefined ? (
    <span className={face}>{words}</span>
  ) : (
    <Link className={face} href={issue.href}>
      {words}
    </Link>
  );
}

function WhoPlace({ who }: { readonly who: CardHeaderWho }) {
  if ("words" in who) return <span>{who.words}</span>;
  return (
    <>
      <Person
        {...(who.beforeAuthor === undefined ? {} : { prefix: who.beforeAuthor })}
        {...(who.afterAuthor === undefined ? {} : { suffix: who.afterAuthor })}
        {...(who.avatar === undefined ? {} : { avatar: who.avatar })}
        value={who.author}
      />
      {who.to !== undefined && who.to.length > 0 ? (
        <span className="flex flex-wrap items-center gap-1">
          <span>to</span>
          {who.to.map((person) => (
            <Person key={person.href ?? person.name ?? person.kind} value={person} />
          ))}
        </span>
      ) : null}
    </>
  );
}

export function CardHeader({ issue, urgency, kind, who, time, status, actions }: CardHeaderProps) {
  const record = status?.record;
  return (
    <>
      <header className={`relative ${actions?.length ? "pt-11 md:pt-0" : ""}`}>
        <div
          className="grid h-9 grid-cols-[minmax(0,1fr)_auto_auto_auto] items-center gap-1 md:h-11 md:grid-cols-[minmax(0,1fr)_auto_auto_auto_auto] md:gap-2"
          data-card-head-line=""
        >
          <div className="min-w-0 text-sm" data-place="issue">
            {issue === undefined ? null : <IssuePlace issue={issue} />}
          </div>
          <div className="flex items-center gap-1" data-place="urgency">
            {urgency === undefined ? null : <Priority compact value={urgency} />}
            {urgency?.urgency === undefined ? null : (
              <Urgency value={urgency.urgency} dataAttributes={urgency.urgencyDataAttributes} />
            )}
          </div>
          <div className="flex h-full w-28 items-center gap-1 text-xs md:w-36" data-place="status">
            {record === undefined ? null : "domain" in record ? (
              <Status value={record} />
            ) : (
              <PlaceStatusMessage message={record} />
            )}
            {status?.wording === undefined ? null : <PlaceStatusMessage message={status.wording} />}
            {status?.write === undefined ? null : <PlaceStatusMessage message={status.write} />}
          </div>
          <div
            className="absolute inset-x-0 top-0 flex h-11 items-center justify-end gap-2 empty:hidden md:static md:h-auto"
            data-place="actions"
          >
            {actions?.length ? <PlaceActions actions={actions} /> : null}
          </div>
          <div
            className="flex size-5 items-center justify-center self-start rounded-md border border-border text-xs"
            data-place="kind"
          >
            {kind === undefined ? null : (
              <>
                <Kind markOnly value={kind} />
                <span {...kind.dataAttributes} className="sr-only">
                  {kind.word}
                </span>
              </>
            )}
          </div>
        </div>
      </header>
      {who === undefined && time === undefined ? null : (
        <div
          className="mt-3 flex min-w-0 flex-wrap items-center gap-x-2 text-xs text-text-muted"
          data-card-byline=""
        >
          <div className="flex min-w-0 flex-wrap items-center gap-1" data-place="who">
            {who === undefined ? null : <WhoPlace who={who} />}
          </div>
          <div data-place="time">{time === undefined ? null : <Time value={time} />}</div>
        </div>
      )}
    </>
  );
}
