import { type ComponentProps, type ReactNode, useId, useState } from "react";

import type { ArtifactOwner } from "../../api/client";
import { useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { type DraftUpload, DraftUploadStatus } from "../artifacts/ArtifactUpload";
import type { MentionField } from "../conversation/MentionField";

export interface AskAnswerActions<Name extends string = string> {
  readonly reasonId: Readonly<Record<Name, string | undefined>>;
  readonly refusedPress: Readonly<Record<Name, () => void>>;
}

interface Answered<Name extends string> {
  readonly draft: string;
  readonly names: ReadonlySet<Name>;
}

type AskAnswerFieldProps = Required<
  Pick<ComponentProps<typeof MentionField>, "body" | "onChange" | "onKeyDown" | "readOnly" | "rows">
> &
  Pick<ComponentProps<typeof MentionField>, "onDrop" | "onPaste">;

const ON_PAGE = {
  reason: pageQuietText,
} as const;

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
  readonly field: (props: AskAnswerFieldProps) => ReactNode;
  readonly keySends?: Name;
  readonly onDraftChange: (text: string) => void;
  /** The host refuses the draft while its own write is out: the field keeps the focus,
   *  `readOnly` in place of `disabled`, and takes no paste, drop or Ctrl/Cmd+Enter. */
  readonly readOnly?: boolean;
  readonly reasonMark?: Readonly<Record<string, string>>;
  readonly refusals: Readonly<Record<Name, string | null>>;
  readonly shownAtOnce?: readonly Name[];
  readonly upload: DraftUpload<UploadDraft>;
  readonly uploadDraft: UploadDraft;
  readonly uploadOwner?: ArtifactOwner;
}): ReactNode {
  const tooltips = useTooltips();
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
  for (const name of names) {
    reasonId[name] = shown.has(name) ? `${reasonBase}-${name}` : undefined;
    refusedPress[name] = () => answer(name);
  }

  return (
    <div className="space-y-2">
      {field({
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
        rows: 2,
      })}
      <DraftUploadStatus upload={upload} />
      {names.map((name) => {
        const reason = refusals[name];
        return reason === null || !shown.has(name) ? null : (
          <p
            className={`text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.reason}`}
            id={reasonId[name]}
            key={name}
            {...reasonMark}
          >
            {reason}
          </p>
        );
      })}
      {actions({ reasonId, refusedPress })}
    </div>
  );
}
