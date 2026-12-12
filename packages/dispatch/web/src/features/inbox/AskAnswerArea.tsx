import { type ComponentProps, type ReactNode, useId, useState } from "react";

import type { ArtifactOwner } from "../../api/client";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { type DraftUpload, DraftUploadStatus } from "../artifacts/ArtifactUpload";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import type { MentionField } from "../conversation/MentionField";

/** What the buttons under the area are given, by the name the host knows each refusal by: the id
 *  of the line showing it, or undefined while none does, and what the button calls when the
 *  refusal swallows its press. Generic over those names, so a host that reads `reasonId.askBack`
 *  where it named `askback` is a type error rather than a button that silently loses its
 *  description. Whether a picture is still out is the host's own, since the upload is (`upload`):
 *  a host draws sends this area never sees. */
export interface AskAnswerActions<Name extends string = string> {
  /** For `RefusableButton`'s `refusalShownBy`: while no line shows the reason the button
   *  describes itself with a hidden one of its own, so its description is there from the start. */
  readonly reasonId: Readonly<Record<Name, string | undefined>>;
  /** For `RefusableButton`'s `onRefusedPress`. */
  readonly refusedPress: Readonly<Record<Name, () => void>>;
}

/** The refusals whose line a press has drawn, and the draft's text they were pressed over. */
interface Answered<Name extends string> {
  readonly draft: string;
  readonly names: ReadonlySet<Name>;
}

/** What the area hands the field its host mounts (`field`): the draft and each edit of it, and the
 *  paste, the drop and the keys, which are the area's own. */
type AskAnswerFieldProps = Required<
  Pick<ComponentProps<typeof MentionField>, "body" | "onChange" | "onKeyDown" | "readOnly" | "rows">
> &
  Pick<ComponentProps<typeof MentionField>, "onDrop" | "onPaste">;

/** The line that says why a send refused, inside `NoTooltips` (`components/tooltips.tsx`): the
 *  new issue page's quiet words, which qualify the field above them. It stands in this table, as
 *  `AskCard`'s colours do, so `theme/text-on-background.test.ts` pairs none of `main`'s words
 *  with the page's ground. */
const ON_PAGE = {
  reason: pageQuietText,
} as const;

/**
 * The one answer area of an ask: the box every writing box mounts, with its reference picker
 * (`features/conversation/MentionField.tsx`), the draft behind it, the line that says why a send
 * refused the reader's press, and the host's uploads, which a file pasted or dropped into the box
 * starts. Its two hosts differ only in the box's row of the writing list and in what they send it
 * with, which they pass as `field` and `actions`: the open ask's Answer and Ask back
 * (`ask-body/AskBody.tsx`, which answers through `useAskAnswerForm`), and the reply box under an
 * answered ask (`AskThread.tsx`). The host mounts the field itself, since the field's row is the
 * host's (`writing`), and the area hands it everything else it holds (`AskAnswerFieldProps`). The
 * draft is the host's - the ask's answer draft or its reply draft (`answer-drafts.ts`,
 * `reply-drafts.ts`) - and so is the upload behind it, because the host is what sends them: the
 * ask's form holds its upload (`useAskAnswerForm`), which outlives a body drawn again for it.
 *
 * A send that refuses the draft carries its reason as its accessible description from the start,
 * which draws nothing, and the line under the box says it only in answer to the reader's act: a
 * press of the refused button, or the Ctrl/Cmd+Enter that sends what it sends (`keySends`). The
 * line goes as the draft's text changes, or as the host's own state takes the refusal away (an
 * option picked), so a refusal back again waits for a press of its own. A reason that answers
 * the reader's pick rather than a press - an approval's "Add a reason to send Request changes" -
 * the host names in `shownAtOnce`, and its line stands as long as it holds.
 *
 * A picked session is a reference written in the draft's text. The comment that Ask back and
 * Reply post carries it to the server, and the server delivers the comment to that session. An
 * answer keeps the reference as a link in its text.
 */
export function AskAnswerArea<Name extends string, UploadDraft>({
  actions,
  draft,
  field,
  keySends,
  onDraftChange,
  readOnly = false,
  reasonMark,
  refusals,
  shownAtOnce = [],
  upload,
  uploadDraft,
  uploadOwner,
}: {
  readonly actions: (state: AskAnswerActions<Name>) => ReactNode;
  readonly draft: string;
  /** The box, which the host mounts with its own row of the writing list and its own label,
   *  handed what the area holds of it. */
  readonly field: (props: AskAnswerFieldProps) => ReactNode;
  /** The refusal whose line the field's Ctrl/Cmd+Enter answers: the send the form submits. */
  readonly keySends?: Name;
  readonly onDraftChange: (text: string) => void;
  /** Inside `NoTooltips`, the host refuses the draft while its own write is out: the field keeps
   *  the focus, `readOnly` in place of `disabled`, and takes no paste, drop or Ctrl/Cmd+Enter. */
  readonly readOnly?: boolean;
  /** The mark of the words each refusal's line holds, where the host divides its own words from
   *  an author's (the ask body's `marks.pageChrome`, `features/ask-body/ask-text.tsx`). */
  readonly reasonMark?: Readonly<Record<string, string>>;
  /** Why each of the host's buttons refuses the draft as it stands, by the name the host knows it
   *  by: each reason is the button's description, and once it answers the reader's act it is shown
   *  on one line under the field, whose id `actions` is handed for the button's
   *  `refusalShownBy`. */
  readonly refusals: Readonly<Record<Name, string | null>>;
  /** The refusals whose line stands while they hold, with no press: a reason that answers the
   *  reader's own pick. */
  readonly shownAtOnce?: readonly Name[];
  /** The uploads behind this draft, which the host holds (`useDraftUpload`): a file pasted or
   *  dropped into the field starts one, the line under the field says one is still out, and the
   *  host holds its own sends while `upload.pending > 0` - including the ones it draws where
   *  this area is not mounted. */
  readonly upload: DraftUpload<UploadDraft>;
  /** The draft a file pasted or dropped here joins, which its press carries (`useDraftUpload`):
   *  a host may draw this area for another ask before the file lands, and the file's text then
   *  goes to the ask it was pasted under, never to the one the area shows. */
  readonly uploadDraft: UploadDraft;
  /** Where a file pasted or dropped into the box goes: the ask's issue, or its document's
   *  project. Without one the field takes a paste as text. */
  readonly uploadOwner?: ArtifactOwner;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const uploading = upload.pending > 0;
  // One area can be on the page twice (a decision block and the margin sheet, a card and its
  // drawer), so the line each button names is this instance's.
  const reasonBase = useId();
  const names = Object.keys(refusals) as Name[];
  const [answered, setAnswered] = useState<Answered<Name>>(() => ({ draft, names: new Set() }));
  // A press's line goes with the draft's text it was pressed over, and with its refusal: the
  // state lets go of both here, as the render that finds them gone draws.
  const held =
    answered.draft === draft ? [...answered.names].filter((name) => refusals[name] !== null) : [];
  if (held.length !== answered.names.size) setAnswered({ draft, names: new Set(held) });
  const shown = new Set([...held, ...shownAtOnce.filter((name) => refusals[name] !== null)]);
  const answer = (name: Name) => {
    if (refusals[name] === null) return;
    setAnswered((current) =>
      current.draft === draft && current.names.has(name)
        ? current
        : { draft, names: new Set([...(current.draft === draft ? current.names : []), name]) }
    );
  };
  const reasonId = {} as Record<Name, string | undefined>;
  const refusedPress = {} as Record<Name, () => void>;
  for (const name of names) {
    reasonId[name] = shown.has(name) ? `${reasonBase}-${name}` : undefined;
    refusedPress[name] = () => answer(name);
  }

  return (
    <div className="space-y-2">
      {/* The box, and inside its own frame the key that sends it (the design's Part 2, 9.2 row
          10b). The line stands at the box's foot, inside its border and out of the text's way:
          nothing of the card's own stands under the box, so the box keeps its place next to
          the newest reply (c-fixes row 12). Its words show while the box is empty, where the
          reader looks before they write and where no draft can reach them; once they write,
          the words hide and the sends under the thread say what they send. */}
      <div className="relative">
        {field({
          body: draft,
          onChange: (change) => onDraftChange(change.body),
          onDrop:
            uploadOwner === undefined
              ? undefined
              : (event) => {
                  if (!readOnly) upload.drop(event, uploadOwner, uploadDraft);
                },
          // A draft sent before its upload lands would go without the picture; the buttons say
          // the upload is what holds them (`busy`), and this key says nothing at all.
          onKeyDown: (event) => {
            const sent = submitOnModifiedEnter(event, { disabled: uploading || readOnly });
            if (sent && keySends !== undefined) answer(keySends);
          },
          onPaste:
            uploadOwner === undefined
              ? undefined
              : (event) => {
                  if (!readOnly) upload.paste(event, uploadOwner, uploadDraft);
                },
          readOnly,
          // Two lines, as `main`'s answer and reply boxes drew, so a phone draws the
          // placeholder whole: one line is the touch floor's 44 px.
          rows: 2,
        })}
        {keySends === undefined ? null : (
          // The page's own word, never the asker's (R21). It stands in the box's own corner
          // from `layout-md` (the width of the frame the card stands in on the new issue page,
          // the window's elsewhere), where the placeholder's one line leaves that corner empty,
          // and under the box below it: at 390 px the placeholder takes both of the box's rows
          // and "Ctrl/⌘+Enter sends" was drawn across its words
          // (`conversation-1196-today-390x844-whole-2.png`; the triage's item 23; 21.2 rule
          // 10).
          //
          // Where it stands under the box, its line stands *in* the room the thread leaves
          // between the box and the reply beside it, never on top of that room: 4 px under the
          // box, its own 16 px line, and the 8 px the negative margin leaves of the thread's
          // 12 px step - one step of the scale, 24 px in all, which is the room row 12 of
          // `e2e/header-ask-card.e2e.ts` reads there. Without it the line added its 20 px to
          // the step and the box stood 32 px from the newest reply.
          //
          // While the box holds words the line stays drawn and only its words hide
          // (`invisible`, `visibility: hidden`). Under the box the line keeps its room, so a box
          // emptied - by the reader, or by a send that takes its words, as a question back does -
          // brings back no line that was not there, and nothing under the box, Answer included,
          // moves from under the reader's pointer. From 768 px up the line stands in the box's
          // corner and takes no room either way. A hidden line also leaves the accessibility
          // tree, so a screen reader reads no hint the page does not show.
          <span
            className={`pointer-events-none mt-1 -mb-2 block text-end text-xs layout-md:absolute layout-md:right-3 layout-md:bottom-2 layout-md:my-0 ${draft === "" ? "" : "invisible"} ${tooltips ? textMutedOnSurface : ON_PAGE.reason}`}
            data-send-hint=""
            {...(reasonMark ?? page?.pageChrome)}
          >
            {ASK_FORM_WORDS.key_sends}
          </span>
        )}
      </div>
      <DraftUploadStatus upload={upload} />
      {names.map((name) => {
        const reason = refusals[name];
        return reason === null || !shown.has(name) ? null : (
          <p
            className={`text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.reason}`}
            id={reasonId[name]}
            key={name}
            // Inside `NoTooltips` the reason is the page's own words where the host does not
            // divide its words from an author's itself (`reasonMark`; R21).
            {...(reasonMark ?? page?.pageChrome)}
          >
            {reason}
          </p>
        );
      })}
      {actions({ reasonId, refusedPress })}
    </div>
  );
}
