import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { InboxRow, MyReplyRow, OpenAskOwner } from "../../api/types";
import { firstGrapheme, StripMeasure, StripText, stripTextLine } from "../../components/strip-text";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { StatusIcon } from "../issue/StatusIcon";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { askIssueKey } from "./ask-name";
import { threadOwner } from "./list-row";

// A zero width keeps the full label out of the grid's min-content width.
// The percentage minimum fills the sized cell and overrides the link's 44 px touch floor.
const stripTitleWidth = "w-0 min-w-full!";

/** A strip label's floor: its first three characters and "…" ("INF…"). */
function stripPrefix(label: string): string {
  return `${label.slice(0, 3)}…`;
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

/** The issue or project document an ask belongs to, as one truncating link: the issue's key and
 *  title, or the document's project and name. Its hover card is always the owner's. With `askId`
 *  the link opens that ask inside its owner (an Inbox row, whose own card is the ask); without it,
 *  the owner itself (an answers row, whose Open already goes to the ask). Outside the phone
 *  strip (`fitStrip`, below), the issue's key is never cut; the title, or the document's whole
 *  name, is what ends in an ellipsis, and the words it cuts carry their whole text as their
 *  tooltip (the design's Part 5, 21.2 rules 4 and 10): a pointer that rests on the words reads
 *  them before the hover card opens.
 *
 *  `fitStrip` is the phone reading view's strip (`PhoneReadingView.tsx`), where the link shares
 *  one line with a question's urgency and four 44 px controls. The title wraps out of sight when
 *  it cannot show a letter and an ellipsis. The key shortens to three characters and an ellipsis
 *  ("INF…"), or stays whole if it has five characters or fewer. Where the strip still needs
 *  room, the key can shorten to one character and an ellipsis.
 *  There the link carries its whole text as a native title because a touch press opens no hover
 *  card. A mouse or keyboard reader of a window below 768 px gets the card and the title both. */
export function AskOwnerLink({
  askId,
  className = "",
  fitStrip = false,
  inboxOwner = false,
  owner,
}: {
  askId?: string;
  /** Flex sizing from the host's line, e.g. `grow`. */
  className?: string;
  /** The phone strip's form: the key may end in an ellipsis, and the link carries a title. */
  fitStrip?: boolean;
  /** Marks the link an Inbox row's `o` binding follows; a group header's link is never one. */
  inboxOwner?: boolean;
  owner: OpenAskOwner;
}): ReactNode {
  const marker = inboxOwner ? "" : undefined;
  const to = askOwnerPath(owner, askId);
  // An owner with neither arm names nothing to link to; the Inbox list draws no link for it.
  if (to === undefined) return null;
  const minWidth = fitStrip ? stripTitleWidth : "min-w-0";
  const issue = owner.issue;
  if (issue !== undefined) {
    const { key, title } = issue;
    const link = (
      <Link
        className={`flex ${minWidth} items-baseline gap-2 text-sm ${linkText} ${linkHoverText} ${className}`}
        data-inbox-owner={marker}
        title={fitStrip ? `${key} ${title}` : undefined}
        to={to}
        {...referenceTriggerProps({ key, kind: "issue" })}
      >
        {fitStrip ? (
          <span className={`${stripTextLine} min-w-0 grow gap-x-2`}>
            <span className="max-w-full shrink-0 truncate font-semibold">{key}</span>
            {title === "" ? null : <StripText>{title}</StripText>}
          </span>
        ) : (
          <>
            <span className="shrink-0 font-semibold">{key}</span>
            <TruncatedText title={`${key} ${title}`}>{title}</TruncatedText>
          </>
        )}
      </Link>
    );
    // A key of five characters or fewer ("TSK-4") is its own floor: "TSK…" would free about
    // 3 px and drop the number that names the item.
    const floor = key.length <= 5 ? key : stripPrefix(key);
    return fitStrip ? <StripTitle floor={floor}>{link}</StripTitle> : link;
  }
  const document = owner.document;
  if (document === undefined) return null;
  const { name, project, slug } = document;
  const label = `${project} · ${name}`;
  const link = (
    <Link
      className={`${minWidth} truncate text-sm font-semibold ${linkText} ${linkHoverText} ${className}`}
      data-inbox-owner={marker}
      title={fitStrip ? label : undefined}
      to={to}
      {...referenceTriggerProps({ kind: "document", project, slug })}
    >
      <TruncatedText title={label}>{label}</TruncatedText>
    </Link>
  );
  return fitStrip ? <StripTitle floor={stripPrefix(label)}>{link}</StripTitle> : link;
}

/** Where an ask's owner opens: with `askId`, the ask inside its issue or project document, else
 *  the owner itself; undefined for an owner with neither arm. */
export function askOwnerPath(owner: OpenAskOwner, askId?: string): string | undefined {
  if (owner.issue !== undefined) {
    const { key } = owner.issue;
    return buildIssuePath(
      askId === undefined ? { key, kind: "issue" } : { id: askId, key, kind: "ask" }
    );
  }
  if (owner.document === undefined) return undefined;
  const { project, slug } = owner.document;
  return buildProjectPath({
    item: askId === undefined ? undefined : { id: askId, kind: "ask" },
    kind: "document",
    project,
    slug,
  });
}

/** An Inbox row's owner: the project document its ask is on, else its issue, named by key alone
 *  where the row was read without its issue object; null for a row with neither. */
export function inboxAskOwner(ask: InboxRow): OpenAskOwner | null {
  const key = askIssueKey(ask);
  if (ask.document !== undefined) return { document: ask.document };
  return key === null ? null : { issue: { key, title: ask.issue?.title ?? key } };
}

/** An Inbox row's owner, which opens the row's ask. A row with neither an issue nor a document
 *  has nothing to link. Only the phone strip sets `fitStrip`, so the owner fits beside the
 *  mark. */
export function InboxOwnerLink({
  ask,
  fitStrip,
  rowOwner,
}: {
  ask: InboxRow;
  fitStrip?: boolean;
  rowOwner: boolean;
}): ReactNode {
  const owner = inboxAskOwner(ask);
  if (owner === null) {
    const label = "Document ask";
    return fitStrip ? (
      <StripTitle floor={stripPrefix(label)} weight="font-normal">
        <TruncatedText className={`${stripTitleWidth} text-sm ${textMutedOnCanvas}`} title={label}>
          {label}
        </TruncatedText>
      </StripTitle>
    ) : (
      <p className={`truncate text-sm ${textMutedOnCanvas}`}>{label}</p>
    );
  }
  const link = (
    <AskOwnerLink
      askId={ask.id}
      className={fitStrip ? undefined : "grow"}
      fitStrip={fitStrip}
      inboxOwner={rowOwner}
      owner={owner}
    />
  );
  // The issue's status as its one compact icon before the key (dispatch://INFRA-6758 R2), where
  // the row's read carries it.
  const status = ask.issue?.status;
  return status === undefined ? (
    link
  ) : (
    <span className="flex min-w-0 grow items-center gap-2">
      <StatusIcon status={status} />
      {link}
    </span>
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
  thread,
}: {
  /** The classes the host's line gives the session's name. */
  className: string;
  thread: MyReplyRow;
}): ReactNode {
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") {
    // The host's classes may cut the name short, so its whole text rides in the title.
    return (
      <span className={className} title={row.session.name}>
        {row.session.name}
      </span>
    );
  }
  const owner = threadOwner(thread);
  return owner === null ? null : <AskOwnerLink className="grow" owner={owner} />;
}
