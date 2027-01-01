import { PaletteScope } from "@legion/design/ui";
import type { KeyboardEvent, ReactNode } from "react";

import { pageComposer } from "../../theme/classes";
import { useAgentText } from "../refs/AgentName";
import { ComposerGoneStatementOffers } from "./ComposerKeptDrafts";
import { targetNameOf } from "./composer-delivery";
import { sendOnEnter } from "./held-composer";
import { keepFocusOnPress, type OutlineControlsProps } from "./MentionComposer";
import { MentionField } from "./MentionField";
import { OutlineKindChips } from "./OutlineKindChips";
import { OutlineTargetLine } from "./OutlineTargetLine";
import { PageSend } from "./PageSend";

export function OutlineControls({
  awayTakes,
  controls,
  dropAway,
  endTarget,
  goneStatements,
  offerLeft,
  onKindChange,
  options,
  outline,
  outlineReason,
  pickerOpen,
  pressedReason,
  pressedReasonId,
  quietTone,
  refusedPress,
  statementLook,
  submitReason,
  takeAway,
}: OutlineControlsProps): ReactNode {
  const {
    body,
    bodyLabel,
    box,
    changed,
    field,
    homes,
    offered,
    onBodyChange,
    pickerIssue,
    pickerProject,
    sending,
    setPickerOpen,
    writes,
  } = controls;
  const text = useAgentText(body, writes, outline.names !== undefined);
  const { upload } = homes;
  const targetName = (target: string): string => targetNameOf(target, options, text.sessionShown);
  return (
    <fieldset className="flex min-w-0 flex-col gap-[3px] border-0 p-0" {...controls.heldFieldset}>
      {outline.target === undefined ? null : (
        <OutlineTargetLine
          clearLabel={outline.cancelReply}
          keepFocusOnPress={keepFocusOnPress}
          onClear={endTarget}
        >
          {outline.target}
        </OutlineTargetLine>
      )}
      {controls.discardPrompt}
      {}
      <div className={`${pageComposer.line} flex-wrap`}>
        <MentionField
          body={body}
          fieldRef={field}
          held={sending}
          issueKey={pickerIssue}
          label={bodyLabel}
          labelHidden
          look={pageComposer.field}
          newlineKey="Shift+Enter"
          onChange={onBodyChange}
          onDrop={homes.drop}
          onKeyDown={(event: KeyboardEvent<HTMLTextAreaElement>) =>
            sendOnEnter(event, pickerOpen, () => {
              if (upload.pending === 0) event.currentTarget.form?.requestSubmit();
            })
          }
          onPaste={homes.paste}
          onPickerOpenChange={setPickerOpen}
          pickerWords={outline.picker}
          placeholder={outline.placeholder}
          project={pickerProject}
          readOnly={changed !== undefined || offered !== undefined}
          targets={
            outline.names === undefined
              ? undefined
              : { label: outline.names.targets, nameOf: targetName }
          }
          writing={dispatchWritingBox(box, writes)}
        />
        {}
        {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only keeps a press on the buttons inside from moving the focus, and each of them is its own control. */}
        <div className={pageComposer.controls} onMouseDown={keepFocusOnPress}>
          <OutlineKindChips
            kind={controls.kind}
            kinds={outline.kinds}
            onKindChange={onKindChange}
          />
          {}
          <div className="ml-1 flex max-md:-my-1 max-[761px]:group-focus-within:my-0">
            <PageSend
              busy={controls.sendBusy}
              mark={controls.sendMark}
              onRefusedPress={refusedPress}
              reason={submitReason}
              reasonShownBy={
                outlineReason !== undefined && submitReason === outlineReason
                  ? controls.footId
                  : pressedReason === undefined
                    ? undefined
                    : pressedReasonId
              }
            >
              {outline.send}
            </PageSend>
          </div>
        </div>
      </div>
      {}
      <p
        className={pressedReason === undefined ? "sr-only" : `text-sm ${quietTone}`}
        id={pressedReasonId}
        role="status"
      >
        {pressedReason}
      </p>
      {controls.keptOffers}
      <PaletteScope name="page">
        <ComposerGoneStatementOffers
          goneStatements={goneStatements}
          goneTakes={awayTakes}
          left={offerLeft}
          onDrop={dropAway}
          onTake={takeAway}
          words={statementLook}
        />
      </PaletteScope>
      {controls.deliveryNotices}
      {controls.sendState}
    </fieldset>
  );
}
