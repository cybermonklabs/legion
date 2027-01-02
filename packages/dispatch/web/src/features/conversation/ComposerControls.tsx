import type { AskUrgency } from "@legion/contracts";
import {
  type DispatchWriting,
  type DispatchWritingBox,
  dispatchWritingBox,
} from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import type { ComponentProps, KeyboardEvent, ReactNode, RefObject } from "react";

import { dsControlBox } from "../../components/design-controls";
import { refusedFor } from "../../components/held-press";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { quoteAccentBorder, quoteBodyText } from "../../theme/classes";
import { postDeletion } from "../refs/post-marks";
import { textSourceOf } from "../refs/text-references";
import { useInHeldFoot, useReplyQuoteInFoot } from "../threads/held-foot-context";
import type { AgentNames } from "./CachedAuthor";
import { ComposerAskSettings } from "./ComposerAskSettings";
import { ComposerFoot } from "./ComposerFoot";
import { ComposerHeader } from "./ComposerHeader";
import { ComposerReplyRow } from "./ComposerReplyRow";
import type { AskOptionDraft } from "./composer-draft";
import { composerPickerScope, TONES } from "./composer-look";
import type {
  ComposerAnchor,
  ComposerKind,
  ComposerOwner,
  ReplyParent,
  ReplyTarget,
} from "./composer-model";
import { OFFER_REFUSAL } from "./composer-words";
import { MentionField, type MentionFieldChange, type MentionFieldHandle } from "./MentionField";
import { ReplyQuote } from "./ReplyQuote";
import type { SentDraft } from "./send-request";
import type { DraftHomes } from "./useDraftHomes";
import type { OfferedDraft } from "./useKeptDrafts";

export function ComposerHead({
  agentNames,
  anchor,
  cancelReply,
  closeOrAsk,
  compact,
  field,
  owner,
  palette,
  replyParent,
  replyTo,
  sending,
  standing,
  title,
}: {
  readonly agentNames: AgentNames;
  readonly anchor: ComposerAnchor | undefined;
  readonly cancelReply: () => void;
  readonly closeOrAsk: () => void;
  readonly compact: boolean;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly owner: ComposerOwner;
  readonly palette: keyof typeof TONES;
  readonly replyParent: ReplyParent | undefined;
  readonly replyTo: ReplyTarget | null;
  readonly sending: boolean;
  readonly standing: boolean;
  readonly title: string;
}): ReactNode {
  const inHeldFoot = useInHeldFoot();
  const quotedInFoot = useReplyQuoteInFoot();
  const quoted = compact ? undefined : anchor;
  return (
    <>
      {quoted === undefined ? null : <ComposerHeader onClose={closeOrAsk} title={title} />}
      <ComposerReplyRow
        cancelReply={cancelReply}
        field={field}
        palette={palette}
        sending={sending}
        standing={standing}
      >
        {replyTo !== null && !(inHeldFoot && standing && !quotedInFoot) && (
          <ReplyQuote
            agentNames={agentNames}
            author={replyTo.actor}
            className="min-w-0 flex-1"
            deleted={postDeletion(replyParent)}
            edited={replyParent?.edited_at}
            excerpt={replyParent === undefined ? "" : replyTo.excerpt}
            excerptTree={replyParent === undefined ? undefined : replyTo.excerptTree}
            palette={palette}
            source={textSourceOf(
              replyTo.parentKind,
              replyTo.id,
              composerPickerScope(owner).pickerIssue,
              replyTo.questionDocument,
              replyTo.actor?.kind
            )}
            to={replyTo.to}
          />
        )}
      </ComposerReplyRow>
      {quoted === undefined ? null : (
        <blockquote className={`border-l-2 pl-2 text-sm ${quoteAccentBorder} ${quoteBodyText}`}>
          {quoted.quote}
        </blockquote>
      )}
    </>
  );
}

export function ComposerFields({
  body,
  bodyLabel,
  box,
  changed,
  compact,
  docked,
  draftTargets,
  field,
  homes,
  inline,
  kind,
  offered,
  onBodyChange,
  owner,
  palette,
  replacement,
  replacementField,
  sending,
  setConfirmingDiscard,
  setPickerOpen,
  setReplacement,
  standing,
  writes,
}: {
  readonly body: string;
  readonly bodyLabel: string;
  readonly box: DispatchWritingBox;
  readonly changed: SentDraft | undefined;
  readonly compact: boolean;
  readonly docked: boolean;
  readonly draftTargets: readonly string[];
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly homes: DraftHomes;
  readonly inline: boolean;
  readonly kind: ComposerKind;
  readonly offered: OfferedDraft | undefined;
  readonly onBodyChange: (change: MentionFieldChange) => void;
  readonly owner: ComposerOwner;
  readonly palette: keyof typeof TONES;
  readonly replacement: string;
  readonly replacementField: RefObject<MentionFieldHandle | null>;
  readonly sending: boolean;
  readonly setConfirmingDiscard: (value: boolean) => void;
  readonly setPickerOpen: (open: boolean) => void;
  readonly setReplacement: (value: string) => void;
  readonly standing: boolean;
  readonly writes: DispatchWriting;
}): ReactNode {
  const { pickerIssue, pickerProject } = composerPickerScope(owner);
  const inHeldFoot = useInHeldFoot();
  return (
    <>
      {kind === "suggestion" ? (
        <MentionField
          body={replacement}
          fieldRef={replacementField}
          held={sending}
          issueKey={pickerIssue}
          label="Replacement"
          onChange={(change) => {
            setReplacement(change.body);
            setConfirmingDiscard(false);
          }}
          onKeyDown={submitOnModifiedEnter}
          project={pickerProject}
          readOnly={offered !== undefined}
          writing={dispatchWritingBox("suggestion-replacement", "suggestion")}
        />
      ) : null}
      <MentionField
        body={body}
        className={docked && !compact ? "mb-2" : undefined}
        draftTargets={draftTargets}
        fieldRef={field}
        held={sending}
        issueKey={pickerIssue}
        label={bodyLabel}
        labelClassName={TONES[palette].label}
        labelHidden={compact}
        onChange={onBodyChange}
        onDrop={homes.drop}
        onKeyDown={(event: KeyboardEvent<HTMLTextAreaElement>) =>
          submitOnModifiedEnter(event, { disabled: homes.upload.pending > 0 })
        }
        onPaste={homes.paste}
        onPickerOpenChange={setPickerOpen}
        placeholder={inHeldFoot && standing ? "Reply" : undefined}
        project={pickerProject}
        readOnly={changed !== undefined || offered !== undefined}
        start={inline ? "line" : "note"}
        writing={dispatchWritingBox(box, writes)}
      />
    </>
  );
}

export function ComposerAskFields({
  addAskOption,
  askOptions,
  kind,
  multiple,
  offered,
  optionLabelFields,
  owner,
  sending,
  setAskOptions,
  setMultiple,
  setUrgency,
  updateAskOption,
  urgency,
}: {
  readonly addAskOption: () => void;
  readonly askOptions: readonly AskOptionDraft[];
  readonly kind: ComposerKind;
  readonly multiple: boolean;
  readonly offered: OfferedDraft | undefined;
  readonly optionLabelFields: RefObject<Array<MentionFieldHandle | null>>;
  readonly owner: ComposerOwner;
  readonly sending: boolean;
  readonly setAskOptions: (options: (current: AskOptionDraft[]) => AskOptionDraft[]) => void;
  readonly setMultiple: (multiple: boolean) => void;
  readonly setUrgency: (urgency: AskUrgency) => void;
  readonly updateAskOption: (index: number, field: "description" | "label", value: string) => void;
  readonly urgency: AskUrgency;
}): ReactNode {
  const { pickerIssue, pickerProject } = composerPickerScope(owner);
  const refusal = offered === undefined ? undefined : OFFER_REFUSAL;
  if (kind !== "ask") return null;
  return (
    <ComposerAskSettings
      multiple={multiple}
      onAddOption={addAskOption}
      onMultipleChange={setMultiple}
      onUrgencyChange={setUrgency}
      refusal={refusal}
      sending={sending}
      urgency={urgency}
    >
      {askOptions.map((option, index) => (
        <div className="flex flex-wrap items-start gap-2" key={option.id}>
          <fieldset
            className="min-w-0 grow basis-16 space-y-2 border-0 p-0"
            disabled={refusal !== undefined}
          >
            <MentionField
              body={option.label}
              fieldRef={(handle) => {
                optionLabelFields.current[index] = handle;
              }}
              held={sending}
              issueKey={pickerIssue}
              label={`Option ${index + 1} label`}
              labelHidden
              onChange={(change) => updateAskOption(index, "label", change.body)}
              onKeyDown={(event) => {
                if (event.key === "Enter" && !inputMethodKey(event)) {
                  event.preventDefault();
                  addAskOption();
                }
              }}
              placeholder="Label"
              project={pickerProject}
              start="line"
              writing={dispatchWritingBox("ask-option-label", "ask")}
            />
            <MentionField
              body={option.description}
              held={sending}
              issueKey={pickerIssue}
              label={`Option ${index + 1} description`}
              labelHidden
              onChange={(change) => updateAskOption(index, "description", change.body)}
              placeholder="Description (optional)"
              project={pickerProject}
              start="line"
              writing={dispatchWritingBox("ask-option-description", "ask")}
            />
          </fieldset>
          <Button
            aria-label={`Remove option ${index + 1}`}
            onClick={() =>
              setAskOptions((current) =>
                current.filter((_option, currentIndex) => currentIndex !== index)
              )
            }
            {...refusedFor(refusal)}
          >
            Remove
          </Button>
        </div>
      ))}
    </ComposerAskSettings>
  );
}

const HELD_FOOT_SEND = `${dsControlBox} py-0! font-semibold`;
const HELD_FOOT_ROW =
  "flex flex-wrap items-center justify-end gap-x-2 gap-y-1 [&>[role=status]]:order-first [&>p]:order-first [&>p]:mr-auto [&>p]:min-w-0";

export function ComposerFootRow(
  props: Omit<ComponentProps<typeof ComposerFoot>, "sendClass">
): ReactNode {
  const inHeldFoot = useInHeldFoot();
  if (!inHeldFoot) return <ComposerFoot {...props} />;
  return (
    <div className={HELD_FOOT_ROW} data-held-foot-send-row="">
      <ComposerFoot {...props} sendClass={HELD_FOOT_SEND} />
    </div>
  );
}
