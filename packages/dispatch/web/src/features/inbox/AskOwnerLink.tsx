import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { firstGrapheme, stepCharacters } from "@legion/contracts/text-cut";
import { CardHeaderIssueTitle } from "@legion/design/compositions";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { InboxRow, MyReplyRow, OpenAskOwner } from "../../api/types";
import { StripMeasure, StripText, stripTextLine } from "../../components/strip-text";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { askIssueKey } from "./ask-name";
import { threadOwner } from "./list-row";

const stripTitleWidth = "w-0 min-w-full!";

function stripPrefix(label: string): string {
  return `${label.slice(0, stepCharacters(label, 0, 3))}…`;
}

function StripTitle({
  children,
  floor,
  weight = "font-semibold",
}: {
  children: ReactNode;
  floor: string;
  weight?: string;
}): ReactNode {
  return (
    <span className="grid min-w-0 grow items-center *:col-start-1 *:row-start-1">
      {children}
      <StripMeasure
        className={`whitespace-nowrap pe-px text-sm ${weight}`}
        text={`${firstGrapheme(floor)}…`}
      />
      <StripMeasure
        className={`whitespace-normal pe-px text-sm [overflow-wrap:anywhere] ${weight}`}
        text={floor}
      />
    </span>
  );
}

export function AskOwnerLink({
  askId,
  cardTitle = false,
  className = "",
  elementTiming,
  fitStrip = false,
  inboxOwner = false,
  owner,
  sizedByKey = false,
}: {
  askId?: string;
  cardTitle?: boolean;
  className?: string;
  elementTiming?: string | undefined;
  fitStrip?: boolean;
  inboxOwner?: boolean;
  owner: OpenAskOwner;
  sizedByKey?: boolean;
}): ReactNode {
  const marker = inboxOwner ? "" : undefined;
  const minWidth = fitStrip ? stripTitleWidth : "min-w-0";
  const timing = { elementtiming: elementTiming };
  const issue = owner.issue;
  if (issue !== undefined) {
    const { key, title } = issue;
    const name = `${key} ${title}`.trim();
    const link = (
      <Link
        aria-label={cardTitle ? name : undefined}
        className={`flex ${minWidth} items-baseline gap-2 text-sm ${linkText} ${linkHoverText} ${className}`}
        data-inbox-owner={marker}
        title={fitStrip || cardTitle ? name : undefined}
        to={buildIssuePath(
          askId === undefined ? { key, kind: "issue" } : { id: askId, key, kind: "ask" }
        )}
        {...referenceTriggerProps({ key, kind: "issue" })}
      >
        {fitStrip ? (
          <span className={`${stripTextLine} min-w-0 grow gap-x-2`}>
            <span className="max-w-full shrink-0 truncate font-semibold" {...timing}>
              {key}
            </span>
            {title === "" ? null : cardTitle ? (
              <CardHeaderIssueTitle title={title} />
            ) : (
              <StripText>{title}</StripText>
            )}
          </span>
        ) : (
          <>
            <span className="shrink-0 font-semibold" {...timing}>
              {key}
            </span>
            {cardTitle ? (
              <CardHeaderIssueTitle title={title} />
            ) : (
              <TruncatedText className={sizedByKey ? "w-0 grow" : ""}>{title}</TruncatedText>
            )}
          </>
        )}
      </Link>
    );
    const floor = key.length <= 5 ? key : stripPrefix(key);
    return fitStrip ? <StripTitle floor={floor}>{link}</StripTitle> : link;
  }
  const document = owner.document;
  if (document === undefined) return null;
  const { name, project, slug } = document;
  const label = `${project} · ${name}`;
  const link = (
    <Link
      className={`${minWidth}${!fitStrip && sizedByKey ? " w-0" : ""} truncate text-sm font-semibold ${linkText} ${linkHoverText} ${className}`}
      data-inbox-owner={marker}
      title={fitStrip ? label : undefined}
      to={buildProjectPath({
        item: askId === undefined ? undefined : { id: askId, kind: "ask" },
        kind: "document",
        project,
        slug,
      })}
      {...referenceTriggerProps({ kind: "document", project, slug })}
      {...timing}
    >
      <TruncatedText elementTiming={elementTiming}>{label}</TruncatedText>
    </Link>
  );
  return fitStrip ? <StripTitle floor={stripPrefix(label)}>{link}</StripTitle> : link;
}

export function InboxOwnerLink({
  ask,
  cardTitle,
  elementTiming,
  fitStrip,
  rowOwner,
  sizedByKey = false,
}: {
  ask: InboxRow;
  cardTitle?: boolean;
  elementTiming?: string | undefined;
  fitStrip?: boolean;
  rowOwner: boolean;
  sizedByKey?: boolean;
}): ReactNode {
  const key = askIssueKey(ask);
  const owner: OpenAskOwner | null =
    ask.document !== undefined
      ? { document: ask.document }
      : key === null
        ? null
        : { issue: { key, title: ask.issue?.title ?? key } };
  if (owner === null) {
    const label = "Document ask";
    return fitStrip ? (
      <StripTitle floor={stripPrefix(label)} weight="font-normal">
        <TruncatedText
          className={`${stripTitleWidth} text-sm ${textMutedOnCanvas}`}
          elementTiming={elementTiming}
          title={label}
        >
          {label}
        </TruncatedText>
      </StripTitle>
    ) : (
      <p className={`truncate text-sm ${textMutedOnCanvas}`} {...{ elementtiming: elementTiming }}>
        {label}
      </p>
    );
  }
  return (
    <AskOwnerLink
      askId={ask.id}
      cardTitle={cardTitle}
      className={fitStrip ? undefined : "grow"}
      elementTiming={elementTiming}
      fitStrip={fitStrip}
      inboxOwner={rowOwner}
      owner={owner}
      sizedByKey={sizedByKey}
    />
  );
}

export function ThreadOwnerLine({
  cardTitle,
  className,
  elementTiming,
  sizedByKey = false,
  thread,
}: {
  cardTitle?: boolean;
  className: string;
  elementTiming?: string | undefined;
  sizedByKey?: boolean;
  thread: MyReplyRow;
}): ReactNode {
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") {
    return (
      <span className={className} title={row.session.name} {...{ elementtiming: elementTiming }}>
        {row.session.name}
      </span>
    );
  }
  const owner = threadOwner(thread);
  return owner === null ? null : (
    <AskOwnerLink
      cardTitle={cardTitle}
      className="grow"
      elementTiming={elementTiming}
      owner={owner}
      sizedByKey={sizedByKey}
    />
  );
}
