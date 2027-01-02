import { type ComponentProps, type ReactNode, useId, useState } from "react";

import type { ArtifactOwner } from "../../api/client";
import { useTooltips } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { type DraftUpload, DraftUploadStatus } from "../artifacts/ArtifactUpload";
import { THREAD_UNREAD_REFUSAL } from "../conversation/composer-words";
import type { MentionField } from "../conversation/MentionField";
import { useInHeldFoot } from "../threads/held-foot-context";
import { ReadWaitLine, useCardReadHold, useReadWaitShown } from "../writes/read-hold";

interface Answered<Name extends string> {
  readonly draft: string;
  readonly names: ReadonlySet<Name>;
}

type AskAnswerFieldProps = Required<
  Pick<
    ComponentProps<typeof MentionField>,
    "body" | "onChange" | "onKeyDown" | "readOnly" | "start"
  >
> &
  Pick<ComponentProps<typeof MentionField>, "onDrop" | "onPaste">;

interface AskAnswerNotesProps {
  readonly held: { readonly below: boolean; readonly words: string | null };
  readonly mark: Readonly<Record<string, string>> | undefined;
  readonly reasons: readonly { readonly id: string; readonly words: string }[];
  readonly upload: ComponentProps<typeof DraftUploadStatus>["upload"];
  readonly waitId: string;
}

export interface AskAnswerParts<Name extends string = string> {
  readonly field: AskAnswerFieldProps;
  readonly notes: AskAnswerNotesProps;
  readonly reasonId: Readonly<Record<Name, string | undefined>>;
  readonly refusedPress: Readonly<Record<Name, () => void>>;
}

const ON_PAGE = {
  reason: pageQuietText,
} as const;

export function AskAnswerNotes({
  held,
  mark,
  reasons,
  upload,
  waitId,
}: AskAnswerNotesProps): ReactNode {
  const tooltips = useTooltips();
  const tone = tooltips ? textMutedOnSurface : ON_PAGE.reason;
  const shown = held.words !== null && !held.below;
  return (
    <>
      <DraftUploadStatus upload={upload} />
      {reasons.map(({ id, words }) => (
        <p className={`text-xs ${tone}`} id={id} key={id} {...mark}>
          {words}
        </p>
      ))}
      <ReadWaitLine id={waitId} mark={mark} place="notes" />
      <div
        aria-atomic="true"
        aria-live="polite"
        className={shown ? `text-xs ${tone}` : "sr-only"}
        data-held-press={shown ? "" : undefined}
        role={held.words === null ? undefined : "status"}
        {...mark}
      >
        {held.words}
      </div>
    </>
  );
}

function HeldBelow({ words }: { readonly words: string | null }): ReactNode {
  const tooltips = useTooltips();
  if (words === null) return null;
  return (
    <p
      aria-hidden="true"
      className={`text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.reason}`}
      data-held-press=""
    >
      {words}
    </p>
  );
}

export function AskAnswerArea<Name extends string, UploadDraft>({
  answerKey,
  children,
  draft,
  heldPress = null,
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
  readonly answerKey?: { readonly name: Name; readonly send: () => void };
  readonly children: (answer: AskAnswerParts<Name>) => ReactNode;
  readonly draft: string;
  readonly heldPress?: string | null;
  readonly keySends?: Name;
  readonly onDraftChange: (text: string) => void;
  readonly readOnly?: boolean;
  readonly reasonMark?: Readonly<Record<string, string>>;
  readonly refusals: Readonly<Record<Name, string | null>>;
  readonly shownAtOnce?: readonly Name[];
  readonly upload: DraftUpload<UploadDraft>;
  readonly uploadDraft: UploadDraft;
  readonly uploadOwner?: ArtifactOwner;
}): ReactNode {
  const uploading = upload.pending > 0;
  const below = !useInHeldFoot();
  const readHeld = useCardReadHold();
  const waitShown = useReadWaitShown();
  const reasonBase = useId();
  const waitId = `${reasonBase}-wait`;
  const names = Object.keys(refusals) as Name[];
  const [answered, setAnswered] = useState<Answered<Name>>(() => ({ draft, names: new Set() }));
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
  const press = (name: Name) => {
    if (refusals[name] === THREAD_UNREAD_REFUSAL) readHeld();
    else answer(name);
  };
  const reasons: { id: string; words: string }[] = [];
  for (const name of names) {
    const id = `${reasonBase}-${name}`;
    const words = refusals[name];
    refusedPress[name] = () => press(name);
    if (words === THREAD_UNREAD_REFUSAL) {
      reasonId[name] = waitShown ? waitId : undefined;
    } else {
      reasonId[name] = shown.has(name) ? id : undefined;
      if (words !== null && shown.has(name)) reasons.push({ id, words });
    }
  }

  return (
    <div className="space-y-2">
      {children({
        field: {
          body: draft,
          onChange: (change) => onDraftChange(change.body),
          onDrop:
            uploadOwner === undefined
              ? undefined
              : (event) => {
                  if (!readOnly) upload.drop(event, uploadOwner, uploadDraft);
                },
          onKeyDown: (event) => {
            if (
              answerKey !== undefined &&
              event.key === "Enter" &&
              event.shiftKey &&
              (event.ctrlKey || event.metaKey) &&
              !inputMethodKey(event)
            ) {
              event.preventDefault();
              if (uploading || readOnly) return;
              press(answerKey.name);
              answerKey.send();
              return;
            }
            const sent = submitOnModifiedEnter(event, { disabled: uploading || readOnly });
            if (sent && keySends !== undefined) press(keySends);
          },
          onPaste:
            uploadOwner === undefined
              ? undefined
              : (event) => {
                  if (!readOnly) upload.paste(event, uploadOwner, uploadDraft);
                },
          readOnly,
          start: "noteTwoByTouch",
        },
        notes: { held: { below, words: heldPress }, mark: reasonMark, reasons, upload, waitId },
        reasonId,
        refusedPress,
      })}
      <ReadWaitLine id={waitId} mark={reasonMark} place="below" />
      {below ? <HeldBelow words={heldPress} /> : null}
    </div>
  );
}
