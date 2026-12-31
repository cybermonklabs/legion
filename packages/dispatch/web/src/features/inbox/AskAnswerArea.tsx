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
  Pick<
    ComponentProps<typeof MentionField>,
    "body" | "onChange" | "onKeyDown" | "readOnly" | "start"
  >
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
  reasonsInField = false,
  refusals,
  shownAtOnce = [],
  upload,
  uploadDraft,
  uploadOwner,
}: {
  readonly actions: (state: AskAnswerActions<Name>) => ReactNode;
  readonly draft: string;
  // biome-ignore lint/plugin/free-element-prop: main's field render prop, which draws the answer's text box; it now also takes the refusal reasons, which the pane's foot draws in the box's head row
  readonly field: (props: AskAnswerFieldProps, reasons?: ReactNode) => ReactNode;
  readonly keySends?: Name;
  readonly onDraftChange: (text: string) => void;
  readonly readOnly?: boolean;
  readonly reasonMark?: Readonly<Record<string, string>>;
  readonly reasonsInField?: boolean;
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

  const shownReasons = names.flatMap((name) => {
    const reason = refusals[name];
    return reason === null || !shown.has(name)
      ? []
      : [
          <p
            className={`text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.reason}`}
            id={reasonId[name]}
            key={name}
            {...reasonMark}
          >
            {reason}
          </p>,
        ];
  });
  const reasons = shownReasons.length === 0 ? null : shownReasons;

  return (
    <div className="space-y-2">
      {field(
        {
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
        reasonsInField ? reasons : undefined
      )}
      <DraftUploadStatus upload={upload} />
      {reasonsInField ? null : reasons}
      {actions({ reasonId, refusedPress })}
    </div>
  );
}
