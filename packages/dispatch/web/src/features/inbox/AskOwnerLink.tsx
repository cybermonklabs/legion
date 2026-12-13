import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { firstGrapheme, stepCharacters } from "@legion/contracts/text-cut";
import { Tooltip } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import { TruncatedText } from "@legion/design/components/TruncatedText";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import { linkHoverText, linkText } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { InboxRow, MyReplyRow, OpenAskOwner } from "../../api/types";
import { StripMeasure, StripText, stripTextLine } from "../../components/strip-text";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { askIssueKey } from "./ask-name";
import { threadOwner } from "./list-row";

// A zero width keeps the full label out of the grid's min-content width.
// The percentage minimum fills the sized cell and overrides the link's 44 px touch floor.
const stripTitleWidth = "w-0 min-w-full!";

/** A strip label's floor: its first three characters and "…" ("INF…"). */
function stripPrefix(label: string): string {
  return `${label.slice(0, stepCharacters(label, 0, 3))}…`;
}

/** Two invisible copies size the title's grid cell. The minimum, the floor's first character
 *  and "…" without wrapping, sets its min-content width; the floor, which may break anywhere,
 *  sets its max-content width. The real label fills the cell without sizing it, and the
 *  generated text adds nothing to the label or its accessible name. */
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
        className={`whitespace-nowrap pe-px type-body ${weight}`}
        text={`${firstGrapheme(floor)}…`}
      />
      <StripMeasure
        className={`whitespace-normal pe-px type-body [overflow-wrap:anywhere] ${weight}`}
        text={floor}
      />
    </span>
  );
}

/** The issue or project document an ask belongs to, as one truncating link: the issue's key and
 *  title, or the document's project and name. Its hover card is always the owner's. With `askId`
 *  the link opens that ask inside its owner (an Inbox row, whose own card is the ask); without it,
 *  the owner itself (an answers row, whose Open already goes to the ask). Outside the phone
 *  strip (`fitStrip`, below), the issue's key is never cut; the title, or the document's whole
 *  name, is what ends in an ellipsis. Neither carries a native title there: the link opens the
 *  owner's hover card (`referenceTriggerProps`), which shows the whole key and title or project
 *  and name, and a title would draw a second tooltip over that card.
 *
 *  `fitStrip` is the phone reading view's strip (`PhoneReadingView.tsx`), where the link shares
 *  one line with a question's urgency and four 44 px controls. The title wraps out of sight when
 *  it cannot show a letter and an ellipsis. The key shortens to three characters and an ellipsis
 *  ("INF…"), or stays whole if it has five characters or fewer. Where the strip still needs
 *  room, the key can shorten to one character and an ellipsis.
 *  There a foundation tooltip supplies the whole text without relying on a native title. */
export function AskOwnerLink({
  askId,
  className = "",
  elementTiming,
  fitStrip = false,
  inboxOwner = false,
  owner,
  sizedByKey = false,
}: {
  askId?: string;
  /** Flex sizing from the host's line, e.g. `grow`. */
  className?: string;
  /** The Element Timing name of the owner's text. Chromium names the box that holds a text in
   *  its paint entry. An issue's key is a flex item at every width, of the link or of the strip's
   *  line inside it. A document's name is held by the link where the link is a block, and by its
   *  `TruncatedText` where `styles.css` makes the link `inline-flex`, so both carry the name. */
  elementTiming?: string | undefined;
  /** The phone strip's form: the key may shorten and a tooltip retains the whole name. */
  fitStrip?: boolean;
  /** Marks the link an Inbox row's `o` binding follows; a group header's link is never one. */
  inboxOwner?: boolean;
  owner: OpenAskOwner;
  /** In a wrapping line, only the issue key counts toward the link's preferred width. */
  sizedByKey?: boolean;
}): ReactNode {
  const marker = inboxOwner ? "" : undefined;
  const minWidth = fitStrip ? stripTitleWidth : "min-w-0";
  const timing = { elementtiming: elementTiming };
  const issue = owner.issue;
  if (issue !== undefined) {
    const { key, title } = issue;
    const link = (
      <Tooltip content={fitStrip ? `${key} ${title}` : undefined}>
        <Link
          className={`flex ${minWidth} items-baseline gap-2 type-body ${linkText} ${linkHoverText} ${className}`}
          data-inbox-owner={marker}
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
              {title === "" ? null : <StripText>{title}</StripText>}
            </span>
          ) : (
            <>
              <span className="shrink-0 font-semibold" {...timing}>
                {key}
              </span>
              <TruncatedText className={sizedByKey ? "w-0 grow" : ""}>{title}</TruncatedText>
            </>
          )}
        </Link>
      </Tooltip>
    );
    // A key of five characters or fewer ("TSK-4") is its own floor: "TSK…" would free about
    // 3 px and drop the number that names the item.
    const floor = key.length <= 5 ? key : stripPrefix(key);
    return fitStrip ? <StripTitle floor={floor}>{link}</StripTitle> : link;
  }
  const document = owner.document;
  // An owner with neither arm names nothing to link to; the Inbox list draws no link for it.
  if (document === undefined) return null;
  const { name, project, slug } = document;
  const label = `${project} · ${name}`;
  const link = (
    <Tooltip content={fitStrip ? label : undefined}>
      <Link
        className={`${minWidth}${!fitStrip && sizedByKey ? " w-0" : ""} truncate type-body font-semibold ${linkText} ${linkHoverText} ${className}`}
        data-inbox-owner={marker}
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
    </Tooltip>
  );
  return fitStrip ? <StripTitle floor={stripPrefix(label)}>{link}</StripTitle> : link;
}

/** An Inbox row's owner, which opens the row's ask. A row read without its issue object names
 *  the issue by key. A row with neither an issue nor a document has nothing to link.
 *  Only the phone strip sets `fitStrip` so the owner fits beside the mark. */
export function InboxOwnerLink({
  ask,
  elementTiming,
  fitStrip,
  rowOwner,
  sizedByKey = false,
}: {
  ask: InboxRow;
  /** The Element Timing name of the owner's text (`AskOwnerLink`). */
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
        <span
          className={`${stripTitleWidth} truncate type-body ${textMutedOnCanvas}`}
          {...{ elementtiming: elementTiming }}
        >
          {label}
        </span>
      </StripTitle>
    ) : (
      <p
        className={`truncate type-body ${textMutedOnCanvas}`}
        {...{ elementtiming: elementTiming }}
      >
        {label}
      </p>
    );
  }
  return (
    <AskOwnerLink
      askId={ask.id}
      className={fitStrip ? undefined : "grow"}
      elementTiming={elementTiming}
      fitStrip={fitStrip}
      inboxOwner={rowOwner}
      owner={owner}
      sizedByKey={sizedByKey}
    />
  );
}

/** A thread row's owner, wherever one is drawn: the short row beside the reading pane, the
 *  card below its width, and the pane's own head. An Agent row belongs to no issue and no
 *  document, so it names the session that answered instead - by the title the session stamped,
 *  or by what every surface calls that kind of row. The three hosts weight and size that name
 *  differently, so each passes its own classes; the owner link takes the line's width either
 *  way. */
export function ThreadOwnerLine({
  className,
  elementTiming,
  sizedByKey = false,
  thread,
}: {
  /** The classes the host's line gives the session's name. */
  className: string;
  /** The Element Timing name of the owner's text (`AskOwnerLink`), or of the session's name,
   *  which the host's line lays out as a flex item. */
  elementTiming?: string | undefined;
  sizedByKey?: boolean;
  thread: MyReplyRow;
}): ReactNode {
  const tooltips = useTooltips();
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") {
    // The host may cut the name short; its tooltip retains the whole session name.
    return (
      <Tooltip content={row.session.name}>
        <span
          className={className}
          tabIndex={tooltips ? 0 : undefined}
          {...{ elementtiming: elementTiming }}
        >
          {row.session.name}
        </span>
      </Tooltip>
    );
  }
  const owner = threadOwner(thread);
  return owner === null ? null : (
    <AskOwnerLink
      className="grow"
      elementTiming={elementTiming}
      owner={owner}
      sizedByKey={sizedByKey}
    />
  );
}
