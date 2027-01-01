import { type ComponentProps, type ReactNode, useId, useState } from "react";

import type { ArtifactOwner } from "../../api/client";
import { useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { type DraftUpload, DraftUploadStatus } from "../artifacts/ArtifactUpload";
import type { MentionField } from "../conversation/MentionField";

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
  readonly mark: Readonly<Record<string, string>> | undefined;
  readonly reasons: readonly { readonly id: string; readonly words: string }[];
  readonly upload: ComponentProps<typeof DraftUploadStatus>["upload"];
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

export function AskAnswerNotes({ mark, reasons, upload }: AskAnswerNotesProps): ReactNode {
  const tooltips = useTooltips();
  return (
    <>
      <DraftUploadStatus upload={upload} />
      {reasons.map(({ id, words }) => (
        <p
          className={`text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.reason}`}
          id={id}
          key={id}
          {...mark}
        >
          {words}
        </p>
      ))}
    </>
  );
}

export function AskAnswerArea<Name extends string, UploadDraft>({
  children,
  draft,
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
  readonly children: (answer: AskAnswerParts<Name>) => ReactNode;
  readonly draft: string;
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
  const reasonBase = useId();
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
  const reasons: { id: string; words: string }[] = [];
  for (const name of names) {
    const id = `${reasonBase}-${name}`;
    const words = refusals[name];
    reasonId[name] = shown.has(name) ? id : undefined;
    refusedPress[name] = () => answer(name);
    if (words !== null && shown.has(name)) reasons.push({ id, words });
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
          start: "noteTwoByTouch",
        },
        notes: { mark: reasonMark, reasons, upload },
        reasonId,
        refusedPress,
      })}
    </div>
  );
}
