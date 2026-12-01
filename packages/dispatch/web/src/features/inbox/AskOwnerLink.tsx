import { inboxThreadRow } from "@legion/contracts";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { InboxRow, MyReplyRow, OpenAskOwner } from "../../api/types";
import { TruncatedText } from "../../components/TruncatedText";
import { linkHoverText, linkText, textMutedOnCanvas } from "../../theme/classes";
import { referenceTriggerProps } from "../refs/RefPreview";
import { buildIssuePath, buildProjectPath } from "../refs/routes";
import { askIssueKey } from "./ask-name";
import { threadOwner } from "./list-row";
import { graphemes, StripMeasure, StripText, stripTextLine } from "./strip-text";

// A zero width keeps the full label out of the grid's min-content width.
// The percentage minimum fills the sized cell and overrides the link's 44 px touch floor.
const stripTitleWidth = "w-0 min-w-full!";

/** A strip prefix ends with an ellipsis. Its one-character form keeps the first grapheme intact. */
function stripPrefix(label: string, length: 1 | 3): string {
  const prefix =
    length === 1 ? (graphemes.segment(label).containing(0)?.segment ?? "") : label.slice(0, 3);
  return `${prefix}…`;
}

/** Two invisible copies size the title's grid cell. The nowrap minimum sets its min-content
 *  width; the breakable floor sets its max-content width. The real label fills the cell without
 *  sizing it, and the generated text adds nothing to the label or its accessible name. */
function StripTitle({
  children,
  floor,
  minimum,
  weight = "font-semibold",
}: {
  children: ReactNode;
  floor: string;
  minimum: string;
  weight?: string;
}): ReactNode {
  return (
    <span className="grid min-w-0 grow items-center *:col-start-1 *:row-start-1">
      {children}
      <StripMeasure className={`whitespace-nowrap pe-px text-sm ${weight}`} text={minimum} />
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
 *  name, is what ends in an ellipsis. Neither carries a native title there: the link opens the
 *  owner's hover card (`referenceTriggerProps`), which shows the whole key and title or project
 *  and name, and a title would draw a second tooltip over that card.
 *
 *  `fitStrip` is the phone reading view's strip (`PhoneReadingView.tsx`), where the link shares
 *  one line with the item's mark and four 44 px controls. The title wraps out of sight when
 *  it cannot show a letter and an ellipsis. The key shortens to three characters and an ellipsis
 *  ("INF…"), or stays whole if it has five characters or fewer. If the mark reaches its minimum
 *  and the strip still needs room, the key can shorten to one character and an ellipsis.
 *  There the link carries its whole text as a native title, as INFRA-6757's architect decided
 *  (dispatch://INFRA-6757/comment/f20c9d77-1261-4b24-a9d5-a69069e5f815): a touch press opens no
 *  hover card, and a mouse or keyboard reader of a window below 768 px gets the card and the
 *  title both. */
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
  const minWidth = fitStrip ? stripTitleWidth : "min-w-0";
  const issue = owner.issue;
  if (issue !== undefined) {
    const { key, title } = issue;
    const link = (
      <Link
        className={`flex ${minWidth} items-baseline gap-2 text-sm ${linkText} ${linkHoverText} ${className}`}
        data-inbox-owner={marker}
        title={fitStrip ? `${key} ${title}` : undefined}
        to={buildIssuePath(
          askId === undefined ? { key, kind: "issue" } : { id: askId, key, kind: "ask" }
        )}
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
            <TruncatedText>{title}</TruncatedText>
          </>
        )}
      </Link>
    );
    if (!fitStrip) return link;
    // "TSK-4" stays whole until the mark reaches its minimum: "TSK…" would save about 3 px
    // and drop the number that names the item.
    const floor = key.length <= 5 ? key : stripPrefix(key, 3);
    return (
      <StripTitle floor={floor} minimum={stripPrefix(key, 1)}>
        {link}
      </StripTitle>
    );
  }
  const document = owner.document;
  // An owner with neither arm names nothing to link to; the Inbox list draws no link for it.
  if (document === undefined) return null;
  const { name, project, slug } = document;
  const label = `${project} · ${name}`;
  const link = (
    <Link
      className={`${minWidth} truncate text-sm font-semibold ${linkText} ${linkHoverText} ${className}`}
      data-inbox-owner={marker}
      title={fitStrip ? label : undefined}
      to={buildProjectPath({
        item: askId === undefined ? undefined : { id: askId, kind: "ask" },
        kind: "document",
        project,
        slug,
      })}
      {...referenceTriggerProps({ kind: "document", project, slug })}
    >
      <TruncatedText>{label}</TruncatedText>
    </Link>
  );
  return fitStrip ? (
    <StripTitle floor={stripPrefix(label, 3)} minimum={stripPrefix(label, 1)}>
      {link}
    </StripTitle>
  ) : (
    link
  );
}

/** An Inbox row's owner, which opens the row's ask. A row read without its issue object names
 *  the issue by key. A row with neither an issue nor a document has nothing to link.
 *  Only the phone strip sets `fitStrip` so the owner fits beside the mark. */
export function InboxOwnerLink({
  ask,
  fitStrip,
  rowOwner,
}: {
  ask: InboxRow;
  fitStrip?: boolean;
  rowOwner: boolean;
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
      <StripTitle
        floor={stripPrefix(label, 3)}
        minimum={stripPrefix(label, 1)}
        weight="font-normal"
      >
        <TruncatedText className={`${stripTitleWidth} text-sm ${textMutedOnCanvas}`} title={label}>
          {label}
        </TruncatedText>
      </StripTitle>
    ) : (
      <p className={`truncate text-sm ${textMutedOnCanvas}`}>{label}</p>
    );
  }
  return (
    <AskOwnerLink
      askId={ask.id}
      className={fitStrip ? undefined : "grow"}
      fitStrip={fitStrip}
      inboxOwner={rowOwner}
      owner={owner}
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
