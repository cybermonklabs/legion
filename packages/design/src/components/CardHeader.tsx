import { type ComponentProps, type MouseEventHandler, type RefCallback, useId } from "react";
import { useActionReservation } from "./action-reservation";
import { Button, type ButtonVariant } from "./Button";
import { CopyButton } from "./CopyButton";
import { Kind } from "./forms/Kind";
import { IssueLink, Link } from "./forms/Link";
import { Person } from "./forms/Person";
import { Priority, Urgency } from "./forms/Priority";
import { Status } from "./forms/Status";
import { Time } from "./forms/Time";
import type { KindValue, PersonValue, PriorityValue, StatusValue, TimeValue } from "./forms/types";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "./Menu";
import { Popover, PopoverPopup, PopoverTrigger } from "./Popover";
import { useTooltips } from "./surface";
import { Tooltip } from "./Tooltip";

/** The sheet's seven places, in its order. */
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

/** Bounded unlinked rich title: plain words plus a callback ref to the foundation's owned div. */
export interface CardHeaderRichTitle {
  readonly words: string;
  readonly rootRef: RefCallback<HTMLDivElement>;
}

/** The issue as one link (status, key and title), or an item's own kind and words. */
export type CardHeaderIssue =
  | {
      readonly kind: "issue";
      readonly status?: StatusValue;
      readonly issueKey: string;
      readonly title: string;
      readonly href: string;
    }
  | {
      readonly kind: "item";
      readonly itemKind?: KindValue;
      readonly title: string;
      readonly href?: string;
      readonly headingLevel?: 3;
      readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
      readonly onNavigate?: MouseEventHandler<HTMLAnchorElement>;
    }
  | {
      readonly kind: "item";
      readonly itemKind?: KindValue;
      readonly title: CardHeaderRichTitle;
      readonly href?: never;
      readonly headingLevel?: 3;
      readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
    };

/** Who made the item, and "to" whom it is asked of; or, where no author is recorded, the words
 *  that say how the item came to be ("asked"), which are words and never an unknown person. */
export type CardHeaderWho =
  | {
      readonly author: PersonValue;
      /** Words before the author, such as "Asked by ". */
      readonly beforeAuthor?: string;
      readonly to?: readonly PersonValue[];
      readonly afterAuthor?: string;
      /** False for a text-only byline, such as the attribution under a deleted comment. */
      readonly avatar?: boolean;
      readonly words?: never;
    }
  | {
      readonly words: string;
      readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
      readonly author?: never;
    };

export type CardHeaderStatusTone = "muted" | "attention" | "progress" | "success" | "danger";

/** A button act: the foundation Button, with its pending, refused and held states. `glyph` is
 *  the path data of a 16 px stroke glyph; an icon-only act keeps `label` as its name. */
export interface CardHeaderButtonAction {
  readonly kind: "button";
  readonly id: string;
  readonly label: string;
  readonly accessibleLabel?: string;
  readonly variant?: ButtonVariant;
  readonly iconOnly?: boolean;
  readonly glyph?: string;
  readonly pending?: boolean;
  readonly disabled?: boolean;
  readonly refused?: string | boolean;
  readonly held?: string | boolean;
  readonly pressed?: boolean;
  readonly expanded?: boolean;
  readonly tooltip?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly onPress: () => void;
}

export interface CardHeaderMenuItem {
  readonly id: string;
  readonly label: string;
  readonly disabled?: boolean;
  readonly onSelect: () => void;
}

/** The "⋯" menu: the foundation Menu, named by `label`. */
export interface CardHeaderMenuAction {
  readonly kind: "menu";
  readonly id: string;
  readonly label: string;
  readonly items: readonly CardHeaderMenuItem[];
  readonly held?: boolean;
  readonly keepSelection?: boolean;
}

export interface CardHeaderCopyAction
  extends Readonly<
    Pick<ComponentProps<typeof CopyButton>, "value" | "what" | "label" | "copiedMark" | "failureIn">
  > {
  readonly kind: "copy";
  readonly id: string;
  readonly text?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
}

export type CardHeaderAction = CardHeaderButtonAction | CardHeaderMenuAction | CardHeaderCopyAction;

/** The words of one status subplace. A long failure or refusal stays readable through its own
 *  disclosure (`detail`), and a recovery is a foundation button (`action`). */
export interface CardHeaderStatusMessage {
  readonly word: string;
  readonly tone?: CardHeaderStatusTone;
  readonly detail?: string;
  readonly attribution?: {
    readonly person: PersonValue;
    readonly time?: TimeValue;
  };
  readonly action?: CardHeaderButtonAction;
  readonly testId?: string;
  readonly dataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly role?: "status" | "alert";
}

/** The status place's three subplaces: the record state, the wording or rewrite state, and the
 *  write state. Independent facts stand side by side. */
export interface CardHeaderStatus {
  readonly record?: StatusValue | CardHeaderStatusMessage;
  readonly wording?: CardHeaderStatusMessage;
  readonly write?: CardHeaderStatusMessage;
}

export interface CardHeaderProps {
  readonly issue?: CardHeaderIssue;
  readonly urgency?: PriorityValue;
  readonly kind?: KindValue;
  readonly who?: CardHeaderWho;
  readonly time?: TimeValue;
  readonly status?: CardHeaderStatus;
  readonly actions?: readonly CardHeaderAction[];
  readonly className?: string;
  readonly "data-testid"?: string;
}

const SUBPLACE_CLASS = "design-card-header-subplace inline-flex min-w-0 items-center gap-1";

const TONE_CLASS: Readonly<Record<CardHeaderStatusTone, string>> = {
  muted: "text-text-muted",
  attention: "text-attention",
  progress: "text-progress",
  success: "text-success",
  danger: "text-danger",
};

function Glyph({ path }: { path: string }) {
  return (
    <svg
      aria-hidden="true"
      className="size-4 shrink-0"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d={path} />
    </svg>
  );
}

const MORE_GLYPH = "M3.5 8h.1M8 8h.1M12.5 8h.1";
const DETAIL_GLYPH = "M8 14a6 6 0 1 0 0-12 6 6 0 0 0 0 12ZM8 7.5V11M8 5v.1";

function ButtonAct({ action }: { action: CardHeaderButtonAction }) {
  const tooltips = useTooltips();
  const descriptionId = useId();
  const staticDescription = !tooltips && action.tooltip !== undefined;
  const shared = {
    ...action.dataAttributes,
    variant: action.variant ?? "ghost",
    pending: action.pending,
    disabled: action.disabled,
    refused: action.refused,
    held: action.held,
    "aria-pressed": action.pressed,
    "aria-expanded": action.expanded,
    "aria-describedby": staticDescription ? descriptionId : undefined,
    onPress: action.onPress,
    "aria-label": action.accessibleLabel,
  };
  const button =
    action.iconOnly && action.glyph !== undefined ? (
      <Button {...shared} iconOnly aria-label={action.label}>
        <Glyph path={action.glyph} />
      </Button>
    ) : (
      <Button {...shared}>
        {action.glyph !== undefined && <Glyph path={action.glyph} />}
        {action.label}
      </Button>
    );
  return (
    <>
      <Tooltip content={action.tooltip}>{button}</Tooltip>
      {staticDescription ? (
        <span className="sr-only" id={descriptionId}>
          {action.tooltip}
        </span>
      ) : null}
    </>
  );
}

function MenuAct({ action }: { action: CardHeaderMenuAction }) {
  return (
    <Menu held={action.held}>
      <MenuTrigger keepSelection={action.keepSelection} aria-label={action.label}>
        <Glyph path={MORE_GLYPH} />
      </MenuTrigger>
      <MenuPopup aria-label={action.label}>
        {action.items.map((item) => (
          <MenuItem key={item.id} disabled={item.disabled} onClick={item.onSelect}>
            {item.label}
          </MenuItem>
        ))}
      </MenuPopup>
    </Menu>
  );
}

function CopyAct({ action }: { action: CardHeaderCopyAction }) {
  return (
    <span className="contents" {...action.dataAttributes}>
      <CopyButton
        value={action.value}
        what={action.what}
        label={action.label}
        copiedMark={action.copiedMark}
        failureIn={action.failureIn}
      >
        {action.text}
      </CopyButton>
    </span>
  );
}

/** Stable action ids keep the control's state and focus while the header's data changes. */
export function HeaderActions({ actions }: { readonly actions: readonly CardHeaderAction[] }) {
  return (
    <>
      {actions.map((action) =>
        action.kind === "menu" ? (
          <MenuAct key={action.id} action={action} />
        ) : action.kind === "copy" ? (
          <CopyAct key={action.id} action={action} />
        ) : (
          <ButtonAct key={action.id} action={action} />
        )
      )}
    </>
  );
}

/** One status subplace's words, its disclosure and its recovery, in its tone. */
export function HeaderStatusMessage({ message }: { readonly message: CardHeaderStatusMessage }) {
  return (
    <>
      <span
        {...message.dataAttributes}
        data-testid={message.testId}
        role={message.role}
        className={`type-meta ${TONE_CLASS[message.tone ?? "muted"]}`}
      >
        {message.attribution === undefined ? (
          message.word
        ) : (
          <>
            <Person
              value={message.attribution.person}
              prefix={`${message.word} `}
              suffix={message.attribution.time === undefined ? undefined : " · "}
            />
            {message.attribution.time !== undefined && <Time value={message.attribution.time} />}
          </>
        )}
      </span>
      {message.detail !== undefined && (
        <Popover>
          <PopoverTrigger aria-label={`Details: ${message.word}`}>
            <Glyph path={DETAIL_GLYPH} />
          </PopoverTrigger>
          <PopoverPopup aria-label={message.word} className="max-w-80">
            <p className="type-meta">{message.detail}</p>
          </PopoverPopup>
        </Popover>
      )}
      {message.action !== undefined && <ButtonAct action={message.action} />}
    </>
  );
}

function IssuePlace({ issue }: { issue: CardHeaderIssue }) {
  if (issue.kind === "issue")
    return (
      <IssueLink
        href={issue.href}
        issueKey={issue.issueKey}
        title={issue.title}
        status={issue.status}
      />
    );
  if (typeof issue.title === "object") {
    return (
      <div className="flex min-w-0 items-start gap-2">
        {issue.itemKind !== undefined && <Kind value={issue.itemKind} />}
        {issue.headingLevel === undefined ? (
          <div
            {...issue.dataAttributes}
            className="design-card-header-rich-title min-w-0 flex-1 font-medium text-text break-words"
            ref={issue.title.rootRef}
          />
        ) : (
          // biome-ignore lint/a11y/useSemanticElements: Lists, quotes and other flow blocks in this title are not legal h3 children.
          <div
            {...issue.dataAttributes}
            aria-level={issue.headingLevel}
            className="design-card-header-rich-title min-w-0 flex-1 font-medium text-text break-words"
            ref={issue.title.rootRef}
            role="heading"
          />
        )}
      </div>
    );
  }
  if (issue.headingLevel === 3) {
    return (
      <div className="flex min-w-0 items-start gap-2">
        {issue.itemKind !== undefined && <Kind value={issue.itemKind} />}
        <h3 className="min-w-0 flex-1 font-medium text-text">
          {issue.href !== undefined ? (
            <Link {...issue.dataAttributes} href={issue.href} onClick={issue.onNavigate}>
              {issue.title}
            </Link>
          ) : (
            <span {...issue.dataAttributes}>{issue.title}</span>
          )}
        </h3>
      </div>
    );
  }
  return (
    <span className="inline-flex min-w-0 items-center gap-2">
      {issue.itemKind !== undefined && <Kind value={issue.itemKind} />}
      {issue.href !== undefined ? (
        <Link {...issue.dataAttributes} href={issue.href} onClick={issue.onNavigate}>
          {issue.title}
        </Link>
      ) : (
        <span {...issue.dataAttributes} className="font-medium text-text">
          {issue.title}
        </span>
      )}
    </span>
  );
}

function WhoPlace({ who }: { who: CardHeaderWho }) {
  if (who.author === undefined)
    return (
      <span {...who.dataAttributes} className="type-meta text-text-muted">
        {who.words}
      </span>
    );
  return (
    <>
      <Person
        value={who.author}
        prefix={who.beforeAuthor}
        suffix={who.afterAuthor}
        avatar={who.avatar}
      />
      {who.to !== undefined && who.to.length > 0 && (
        <span className="flex flex-wrap items-center gap-1 ps-[var(--size-indent)]">
          <span className="type-meta text-text-muted">to</span>
          {who.to.map((person, index) => (
            <Person key={`${person.kind}-${person.name ?? "unknown"}-${index}`} value={person} />
          ))}
        </span>
      )}
    </>
  );
}

function RecordSubplace({ record }: { record: StatusValue | CardHeaderStatusMessage }) {
  return "domain" in record ? <Status value={record} /> : <HeaderStatusMessage message={record} />;
}

/**
 * A card's or an item's header, from the sheet's seven places and no other part. Groups, in
 * order: `issue`, `urgency` and `kind` (the first line's right end) on the first line; `who`,
 * `time`, `status` and `actions` (the second line's right end) on the second. Below a 32 rem
 * frame the groups take four lines: `issue` and `kind`, `urgency`, `who` and `time`, then
 * `status` and `actions`. Every place keeps its cell when empty, and the status place keeps 40 by
 * 180 px with its three subplaces, so a change of state replaces words in place and moves no
 * other place.
 */
export function CardHeader({
  issue,
  urgency,
  kind,
  who,
  time,
  status,
  actions,
  className,
  "data-testid": testId,
}: CardHeaderProps) {
  const actionsRef = useActionReservation(undefined, true);
  return (
    <header
      className={["design-card-header-frame", className].filter(Boolean).join(" ")}
      data-testid={testId}
    >
      <div className="design-card-header type-body">
        <div className="design-card-header-issue" data-place="issue">
          {issue !== undefined && <IssuePlace issue={issue} />}
        </div>
        <div
          className="design-card-header-urgency flex flex-wrap items-center gap-2"
          data-place="urgency"
        >
          {urgency !== undefined && <Priority value={urgency} />}
          {urgency?.urgency !== undefined && (
            <Urgency value={urgency.urgency} dataAttributes={urgency.urgencyDataAttributes} />
          )}
        </div>
        <div className="design-card-header-kind" data-place="kind">
          {kind !== undefined && <Kind value={kind} />}
        </div>
        <div className="design-card-header-who flex flex-col gap-1" data-place="who">
          {who !== undefined && <WhoPlace who={who} />}
        </div>
        <div className="design-card-header-time" data-place="time">
          {time !== undefined && <Time value={time} />}
        </div>
        <div
          className="design-card-header-status min-h-[var(--size-status-place-height)] min-w-[var(--size-status-place-min-width)]"
          data-place="status"
        >
          <span className={SUBPLACE_CLASS} data-status-subplace="record">
            {status?.record !== undefined && <RecordSubplace record={status.record} />}
          </span>
          <span className={SUBPLACE_CLASS} data-status-subplace="wording">
            {status?.wording !== undefined && <HeaderStatusMessage message={status.wording} />}
          </span>
          <span className={SUBPLACE_CLASS} data-status-subplace="write">
            {status?.write !== undefined && <HeaderStatusMessage message={status.write} />}
          </span>
        </div>
        <div
          className="design-card-header-actions flex flex-wrap items-center gap-2"
          data-place="actions"
          ref={actionsRef}
        >
          {actions !== undefined && <HeaderActions actions={actions} />}
        </div>
      </div>
    </header>
  );
}
