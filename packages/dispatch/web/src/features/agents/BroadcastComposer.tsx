import { DELIVERY_CAPABILITIES } from "@legion/contracts/dispatch-api-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button, Chip, XL_CLEARANCE_FOR_28 } from "@legion/design/ui";
import { type ReactNode, type Ref, useId, useRef, useState } from "react";

import type { Agent, MessageDeliveryMode } from "../../api/types";
import { CappedGroup, LAYOUT_GROUP_MAX } from "../../components/CappedGroup";
import { CONTROL } from "../../components/control-names";
import { armHeldClick, heldPress } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useFootInset } from "../../hooks/useFootInset";
import { overPageBoxLimit } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  textMutedOnSurface,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { capabilityLabel, deliveryCapabilities, deliveryMode } from "../conversation/delivery";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { AgentName, type AgentPart, AgentParts, useAgentText } from "../refs/AgentName";
import { NARROW_OR_SHORT_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import {
  type BroadcastPlan,
  type BroadcastSendState,
  broadcastSendState,
  type ComposedBroadcast,
} from "./broadcast-plan";
import type { BroadcastSend } from "./broadcast-queue";

const composerLineLayout =
  "mt-2 text-sm narrow-or-short:order-2 narrow-or-short:col-start-2 narrow-or-short:mt-0 narrow-or-short:max-h-12 narrow-or-short:min-w-0 narrow-or-short:overflow-y-auto narrow-or-short:text-xs narrow-or-short:[overflow-wrap:anywhere] short:order-3 short:col-span-4 short:col-start-1 short:max-h-4";
const COMPACT_RECIPIENTS_SHOWN = 1;

export function BroadcastComposer({
  agents,
  body,
  children: issuePicker,
  chosenOpen: pageChosenOpen,
  delivery,
  fieldRef,
  held = false,
  mode,
  onBody,
  onDelivery,
  onChosenOpen,
  pageFoot = false,
  selected,
  onDeselect,
}: {
  agents: readonly Agent[];
  body: string;
  children?: ReactNode;
  chosenOpen?: boolean;
  delivery: MessageDeliveryMode;
  fieldRef?: Ref<MentionFieldHandle | null>;
  held?: boolean;
  mode:
    | {
        kind: "broadcast";
        composed: ComposedBroadcast;
        defaulted: boolean;
        onSend: (send: BroadcastSend, plan: BroadcastPlan) => void;
      }
    | {
        kind: "comment";
        issueKey: string;
        limitRefusal: string | null;
        onSend: () => void;
      };
  onBody: (body: string) => void;
  onDelivery: (delivery: MessageDeliveryMode) => void;
  onDeselect: (sessionID: string) => void;
  onChosenOpen?: (open: boolean) => void;
  pageFoot?: boolean;
  selected: ReadonlySet<string>;
}): ReactNode {
  const isBroadcast = mode.kind === "broadcast";
  const plan = isBroadcast ? mode.composed.plan : undefined;
  const hasExclusions = plan !== undefined && plan.excluded.length > 0;
  const [modeListOpen, setModeListOpen] = useState(false);
  const [ownChosenOpen, setOwnChosenOpen] = useState(false);
  const chosenOpen = pageChosenOpen ?? ownChosenOpen;
  const asideOnly =
    isBroadcast && mode.defaulted && delivery === "aside"
      ? agents.filter((agent) => {
          const capabilities = deliveryCapabilities(agent);
          return (
            selected.has(agent.session_id) &&
            capabilities.includes("aside") &&
            !capabilities.includes("btw")
          );
        })
      : [];
  const asideLine: AgentPart[] = [
    "Sending as Aside: ",
    ...asideOnly.flatMap((agent, index): AgentPart[] => [
      ...(index === 0 ? [] : [" and "]),
      { sessionId: agent.session_id, storedTitle: agent.title },
    ]),
    ` ${asideOnly.length > 1 ? "do" : "does"} not advertise BTW.`,
  ];
  const text = useAgentText(selected);
  const limitRefusal = isBroadcast ? null : mode.limitRefusal;
  const limitNotice = limitRefusal === null ? null : [limitRefusal];
  const sendState: BroadcastSendState =
    plan !== undefined
      ? broadcastSendState(plan, delivery, body)
      : {
          label: `Send to ${selected.size}`,
          notice: limitNotice,
          refusal: limitNotice ?? (body.trim() === "" ? ["Type a message first."] : null),
          refusalOnNotice: limitNotice !== null,
        };
  const refusal = sendState.refusal === null ? null : sendState.refusal.map(text.part).join("");
  const noticeId = useId();
  const send = () => {
    if (held || refusal !== null) return;
    if (mode.kind === "comment") {
      mode.onSend();
    } else {
      mode.onSend(
        {
          input: mode.composed.input,
          key: mode.composed.key,
          picked: !mode.defaulted,
          selected: [...selected],
          unseen: mode.composed.unseen,
        },
        mode.composed.plan
      );
    }
  };
  const sectionRef = useRef<HTMLElement>(null);
  useFootInset(sectionRef, pageFoot, "page");
  const compact = useMediaQuery(NARROW_OR_SHORT_VIEWPORT_QUERY);
  const noticeWarns = sendState.refusalOnNotice || hasExclusions;
  const noticeTakesAside = !sendState.refusalOnNotice && !hasExclusions && asideOnly.length > 0;
  const noticeNamesAgent =
    noticeTakesAside || sendState.notice?.some((part) => typeof part !== "string") === true;
  const noticeClass = `${composerLineLayout} ${noticeWarns ? dangerText : textMutedOnSurface}`;
  const notice =
    sendState.notice === null ? (
      asideOnly.length > 0 ? (
        <p className={`${composerLineLayout} ${textMutedOnSurface}`} tabIndex={-1}>
          <AgentParts parts={asideLine} />
        </p>
      ) : null
    ) : noticeNamesAgent ? (
      <p className={noticeClass} id={noticeId} tabIndex={-1}>
        <AgentParts parts={sendState.notice} />
        {noticeTakesAside ? (
          <>
            {" "}
            <AgentParts parts={asideLine} />
          </>
        ) : null}
      </p>
    ) : (
      <section aria-label="Notice for this send" className={noticeClass}>
        <p id={noticeId}>
          <AgentParts parts={sendState.notice} />
        </p>
      </section>
    );
  const chipOnOneLine = compact && !chosenOpen;
  const heading =
    plan !== undefined
      ? `Broadcast to ${plan.recipients.length} of ${selected.size} selected`
      : `Comment mentioning ${selected.size} selected`;

  return (
    <section
      aria-label={isBroadcast ? "Broadcast" : "Issue comment"}
      className={`max-h-[50vh] overflow-y-auto rounded-lg border p-3 narrow-or-short:sticky narrow-or-short:bottom-0 narrow-or-short:z-(--layer-page-bar) narrow-or-short:mt-3 narrow-or-short:grid narrow-or-short:grid-cols-[auto_minmax(0,1fr)_auto] narrow-or-short:items-center narrow-or-short:gap-2 short:grid-cols-[auto_minmax(0,1fr)_auto_auto] ${card} ${borderDefault}`}
      ref={sectionRef}
    >
      <h2
        className={`text-sm font-semibold narrow-or-short:col-span-full narrow-or-short:truncate short:col-span-1 ${textPrimaryOnCanvas}`}
        title={heading}
      >
        {heading}
      </h2>
      <CappedGroup
        className={`mt-2 flex flex-wrap items-center gap-2 ${XL_CLEARANCE_FOR_28} narrow-or-short:col-span-full narrow-or-short:mt-0 short:col-span-3 [&>li]:min-w-0 [&>li]:max-w-full`}
        label="agents"
        list="Selected agents"
        max={compact ? COMPACT_RECIPIENTS_SHOWN : LAYOUT_GROUP_MAX}
        name="chosen-agents"
        onOpenChange={onChosenOpen ?? setOwnChosenOpen}
        open={chosenOpen}
      >
        {[...selected].map((sessionID) => {
          const agent = agents.find((candidate) => candidate.session_id === sessionID);
          const left = plan?.excluded.find((item) => item.sessionID === sessionID);
          const note = left ?? plan?.unchecked.find((item) => item.sessionID === sessionID);
          const noteText = note === undefined ? "" : ` · ${note.reason}`;
          const words = text.sessionText(sessionID, agent?.title);
          return (
            <AgentName
              className="flex min-w-0 max-w-full items-center"
              key={sessionID}
              kind="control"
              sessionId={sessionID}
              storedTitle={agent?.title}
            >
              {() => (
                <span className="flex min-w-0 narrow-or-short:max-w-40">
                  <Chip
                    {...heldPress(held, () => onDeselect(sessionID))}
                    data-control={CONTROL.chip}
                    label={`${words}${noteText}`}
                    removable={{
                      title: `Remove ${words} from this ${isBroadcast ? "broadcast" : "comment"}`,
                    }}
                    size="page"
                    title={chipOnOneLine ? `${words}${noteText}` : undefined}
                    tone={left === undefined ? "muted" : "danger"}
                    wrap={!chipOnOneLine}
                  />
                </span>
              )}
            </AgentName>
          );
        })}
      </CappedGroup>
      <div className="mt-2 flex flex-wrap items-center gap-2 narrow-or-short:order-2 narrow-or-short:mt-0">
        {}
        <MultiSelect
          ariaDisabled={held}
          emptyMessage="No mode matches that."
          label="Delivery mode"
          mode="single"
          onOpenChange={(next) => setModeListOpen(next && !held)}
          onPick={(picked) => {
            if (held) return;
            const next = deliveryMode(picked);
            if (next !== undefined && next !== delivery) onDelivery(next);
          }}
          open={modeListOpen}
          optionLabel={capabilityLabel}
          options={DELIVERY_CAPABILITIES}
          searchLabel="Search delivery modes"
          size="comfortable"
          triggerClassName={`rounded-lg border text-left text-sm ${inputClasses(true)}`}
          value={delivery}
        />
      </div>
      {issuePicker === undefined ? null : (
        <div className="mt-2 narrow-or-short:col-span-full narrow-or-short:mt-0">{issuePicker}</div>
      )}
      {}
      <MentionField
        body={body}
        className={`${overPageBoxLimit} narrow-or-short:mt-0 narrow-or-short:[--growing-limit:8rem] narrow-or-short:[--growing-start-lines:1] narrow-or-short:[--growing-start:4rem]! short:[--growing-limit:4rem]`}
        fieldRef={fieldRef}
        held={held}
        issueKey={isBroadcast ? undefined : mode.issueKey}
        label="Broadcast message"
        labelClassName="mt-2 block w-full narrow-or-short:order-1 narrow-or-short:col-span-full narrow-or-short:mt-0 short:col-span-2"
        labelHidden
        onChange={(change) => onBody(change.body)}
        onKeyDown={(event) => submitOnModifiedEnter(event, { onFormlessSubmit: send })}
        placeholder={
          isBroadcast
            ? "One message, sent to each selected agent"
            : "One comment, mentioning each selected agent"
        }
        start="noteThreeByTouch"
        writing={dispatchWritingBox("broadcast", isBroadcast ? "broadcast" : "comment")}
      />
      {notice}
      <div className="mt-2 flex narrow-or-short:order-2 narrow-or-short:col-start-3 narrow-or-short:mt-0 narrow-or-short:justify-self-end short:col-start-4">
        <Button
          aria-describedby={
            sendState.notice === null || sendState.refusalOnNotice ? undefined : noticeId
          }
          onClick={(event) => {
            armHeldClick(event);
            send();
          }}
          pending={held}
          refused={
            refusal !== null && sendState.refusalOnNotice
              ? { id: noticeId, words: refusal }
              : (refusal ?? undefined)
          }
          variant="primary"
        >
          {held ? "Sending…" : sendState.label}
        </Button>
      </div>
    </section>
  );
}
