import { DELIVERY_CAPABILITIES } from "@legion/contracts/dispatch-api-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { CappedGroup, LAYOUT_GROUP_MAX } from "@legion/design/components/CappedGroup";
import { Chip } from "@legion/design/components/Chip";
import { heldPress } from "@legion/design/components/held-press";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { RefusableButton } from "@legion/design/components/RefusableButton";
import { useTooltips } from "@legion/design/components/surface";
import { Tooltip } from "@legion/design/components/Tooltip";
import { useFootInset } from "@legion/design/hooks/useFootInset";
import { useMediaQuery } from "@legion/design/hooks/useMediaQuery";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  textMutedOnSurface,
  textPrimaryOnCanvas,
} from "@legion/design/theme/shell-classes";
import { type ReactNode, useId, useRef, useState } from "react";
import type { Agent, MessageDeliveryMode } from "../../api/types";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { capabilityLabel, deliveryMode } from "../conversation/delivery";
import { MentionField } from "../conversation/MentionField";
import {
  AgentControl,
  AgentControlName,
  type AgentPart,
  AgentParts,
  useAgentText,
} from "../refs/AgentName";
import { NARROW_OR_SHORT_VIEWPORT_QUERY } from "../shell/viewport-queries";
import {
  type BroadcastPlan,
  type BroadcastSendState,
  broadcastSendState,
  type ComposedBroadcast,
} from "./broadcast-plan";
import type { BroadcastSend } from "./broadcast-queue";

/** The composer's one notice slot: the recipient limit, the exclusions, or the mode the selection
 *  sends in, one at a time. In the compact grid it sits between the mode and Send on a narrow
 *  screen, three lines high, and is the third and last row on a short one, one line high; a
 *  longer notice scrolls up and down inside that height rather than being cut, so the composer
 *  keeps its height budget and a touch reader, who has no hover, reads every word of it: Send's
 *  refusal and its remedy among them. It wraps and never scrolls sideways. Every exclusion is
 *  also on the excluded agent's own chip, which says its reason in words. A refusal or an
 *  exclusion reads as a warning; the Not confirmed line alone, and the mode alone, do not. */
const composerLineLayout =
  "mt-2 type-body narrow-or-short:order-2 narrow-or-short:col-start-2 narrow-or-short:mt-0 narrow-or-short:max-h-12 narrow-or-short:min-w-0 narrow-or-short:overflow-y-auto narrow-or-short:type-meta narrow-or-short:[overflow-wrap:anywhere] short:order-3 short:col-span-4 short:col-start-1 short:max-h-4";
const COMPACT_RECIPIENTS_SHOWN = 1;

/**
 * The broadcast a selection is waiting to become: one body, one mode, and one message per
 * recipient. Selection is what the human ticked, so a recipient that a later filter hides is
 * still listed here rather than silently dropped; every selected session is named, including
 * the ones this mode leaves out. It follows the list and sticks to the viewport's bottom, so
 * appearing costs no layout above the rows: the checkbox that summoned it stays under the
 * pointer. A long recipient list scrolls inside it rather than growing it past half the screen.
 * Send hands the request to its host (`mode.onSend`) at the press: `composed`, which
 * `composedBroadcast` decides - the restored request word for word while one is kept, else the
 * live plan under the composition's key - with the plan the composer shows for it, so a session
 * that has come back since a refused send is shown as not in the request being re-sent. A
 * selected session the agent list could not vouch for (`unchecked`: missing from a list that is
 * not current) keeps its place in the send, and its chip says its state is unknown, not gone.
 *
 * Its groups, in this order: Heading ("Broadcast to N of M selected"), Recipients (the chosen
 * agents: ten, then "+N"), Mode (the delivery picker), Message, Notice (the one line: the limit,
 * the Excluded line, the Not confirmed line) and Send. On a wide screen each is a line of its own.
 * On a narrow or short screen (`narrow-or-short`, styles.css) the composer is a compact grid, so
 * it takes about a third of a phone screen: the heading on one line, the recipients on one line
 * (the first chip, its name and reason on one line that ends in an ellipsis with the whole as its
 * title, then "+N" for the rest; the notice names every excluded and not confirmed recipient
 * whole), the message sized to its text (`field-sizing`) from two rows up to `max-h-32`, and Mode,
 * Notice and Send on one line. A short screen (a phone in landscape) folds that into three rows -
 * heading beside the recipients, then the message beside the mode and Send, then the Notice
 * alone, one line high - with the message held at two rows. `min-h-16` is important because
 * the unlayered 44 px floor in `styles.css` would otherwise override it below 1280 px when
 * any pointer is coarse and shrink the box on its first character. Elsewhere these classes
 * do not apply, and the recipients show the first ten, wrapping, then "+N". The page keeps
 * whether the reader opened "+N" (`chosenOpen`), even if the composer goes away. When it is
 * open, the recipients wrap onto as many lines as they need, and the composer scrolls inside
 * its half of the screen.
 *
 * One definition for the Agents page and the Inbox's compose dialog. The dialog holds its Send
 * (`held`) while its own send is out; the Agents page holds nothing here, since its Send hands
 * the request to its queue at the press and the composer goes with the selection.
 */
export function BroadcastComposer({
  agents,
  body,
  chosenOpen: pageChosenOpen,
  delivery,
  held = false,
  children,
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
  /** Whether the reader opened the recipients past their "+N"; the page holds it. */
  chosenOpen?: boolean;
  delivery: MessageDeliveryMode;
  /** Holds Send by `aria-disabled` while the host's send is out, rather than disabling it, so the
   *  button the reader pressed keeps the focus (`RefusableButton`'s `busy`); the message box, the
   *  mode and the recipients' chips are held with it, so what is shown is what went out. */
  held?: boolean;
  /** The Inbox's optional issue picker; the Agents page does not show it. */
  children?: ReactNode;
  mode:
    | {
        kind: "broadcast";
        composed: ComposedBroadcast;
        /** Whether `delivery` is the selection's own mode rather than one the sender picked. */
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
  /** Registers this section in the foot's page layer (`useFootInset`), for the Agents page's narrow
   *  and short screens where `BroadcastFoot` has no box (`contents`). Elsewhere - the Inbox's
   *  compose dialog - the composer is not a page foot. */
  pageFoot?: boolean;
  selected: ReadonlySet<string>;
}): ReactNode {
  const isBroadcast = mode.kind === "broadcast";
  const plan = isBroadcast ? mode.composed.plan : undefined;
  const hasExclusions = plan !== undefined && plan.excluded.length > 0;
  const [modeListOpen, setModeListOpen] = useState(false);
  const tooltips = useTooltips();
  const [ownChosenOpen, setOwnChosenOpen] = useState(false);
  const chosenOpen = pageChosenOpen ?? ownChosenOpen;
  // The selection's own mode, named when it is not the broadcast's usual BTW, so the reader knows
  // what their words become: an Aside, because a selected session takes Aside and not BTW.
  const asideOnly =
    isBroadcast && mode.defaulted && delivery === "aside"
      ? agents.filter((agent) => {
          const capabilities = agent.capabilities ?? [];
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
  const text = useAgentText();
  // The server counts the `session_ids` it is sent - these recipients - against the shared limit
  // and refuses a send over it; saying so before Send saves the round trip. The notice line is
  // Send's reason when it refuses for the limit or for nobody to reach; otherwise it still bears
  // on the send, so Send is described by it.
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
  // The button carries its refusal as text (its `title`, and its own hidden reason line where no
  // line on screen shows it), so a refusal naming agents names them as `AgentName` does.
  const refusal = sendState.refusal === null ? null : sendState.refusal.map(text.part).join("");
  const noticeId = useId();
  /** The same send for the button and Ctrl/Cmd+Enter, including when the host holds the write
   *  or refuses the draft. This composer has no form to submit. */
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
        },
        mode.composed.plan
      );
    }
  };
  // On a narrow or short screen this section is what sticks to the foot of the page's scroll
  // (`BroadcastFoot` has no box there), in the foot's page layer (`@legion/design/hooks/useFootInset` lists
  // the foot's layers and the elements in each). Elsewhere that wrapper holds it and sticks
  // instead, and the wrapper's band holds the section's, so the section's band changes no inset
  // and no ceiling there: it registers on every screen.
  const sectionRef = useRef<HTMLElement>(null);
  useFootInset(sectionRef, pageFoot, "page");
  const compact = useMediaQuery(NARROW_OR_SHORT_VIEWPORT_QUERY);
  // The notice is a warning when it refuses Send or names an excluded agent; a notice that is
  // only the Not confirmed line is context, as the mode's own line is.
  const noticeWarns = sendState.refusalOnNotice || hasExclusions;
  // A notice that is only the Not confirmed line leaves room for why the selection goes as an
  // Aside; the limit and the Excluded line take the slot themselves.
  const noticeTakesAside = !sendState.refusalOnNotice && !hasExclusions && asideOnly.length > 0;
  // On a narrow or short screen the notice slot scrolls, and Firefox makes a box that scrolls a
  // Tab stop of its own, as every engine does for one that holds no control. A line that names an
  // agent takes no stop (-1): each agent it names is a link (`AgentName`), the Tab stop that
  // brings that part of the line into view, and the arrow keys scroll the line from it. A line of
  // words alone, as the recipient limit's is, keeps the stop, the one way a keyboard reader
  // scrolls it, as a region named for what it holds. The name is on a box around the words and
  // never on the words `noticeId` names, which describe Send: named, they would be read as their
  // name in place of their words.
  const noticeNamesAgent =
    noticeTakesAside || sendState.notice?.some((part) => typeof part !== "string") === true;
  const noticeClass = `${composerLineLayout} ${noticeWarns ? dangerText : textMutedOnSurface}`;
  const notice =
    sendState.notice === null ? (
      asideOnly.length > 0 ? (
        // The Aside line names each agent it is about, a link each: no stop of its own (above).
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
  // On a narrow or short screen the heading shares its line and ends in an ellipsis, so its
  // whole words are its title too.
  const heading =
    plan !== undefined
      ? `Broadcast to ${plan.recipients.length} of ${selected.size} selected`
      : `Comment mentioning ${selected.size} selected`;

  return (
    <section
      aria-label={isBroadcast ? "Broadcast" : "Issue comment"}
      className={`max-h-[50vh] overflow-y-auto rounded-card border p-3 narrow-or-short:sticky narrow-or-short:bottom-0 narrow-or-short:z-popup narrow-or-short:mt-3 narrow-or-short:grid narrow-or-short:grid-cols-[auto_minmax(0,1fr)_auto] narrow-or-short:items-center narrow-or-short:gap-2 short:grid-cols-[auto_minmax(0,1fr)_auto_auto] ${card} ${borderDefault}`}
      ref={sectionRef}
    >
      <Tooltip content={heading}>
        {/* biome-ignore lint/a11y/noNoninteractiveTabindex: a heading the narrow layout shortens has no existing keyboard owner for its whole words. */}
        <h2
          className={`type-body font-semibold narrow-or-short:col-span-full narrow-or-short:truncate short:col-span-1 ${textPrimaryOnCanvas}`}
          tabIndex={tooltips ? 0 : undefined}
        >
          {heading}
        </h2>
      </Tooltip>
      <CappedGroup
        className="mt-2 flex flex-wrap items-center gap-2 narrow-or-short:col-span-full narrow-or-short:mt-0 short:col-span-3 [&>li]:min-w-0 [&>li]:max-w-full"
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
            // The deselect button keeps the name; the agent's live link sits beside it.
            <AgentControl
              className="flex min-w-0 max-w-full items-center"
              key={sessionID}
              subject={{ sessionId: sessionID, storedTitle: agent?.title }}
            >
              <Chip
                {...heldPress(held, () => onDeselect(sessionID))}
                removable={{
                  title: `Remove ${words} from this ${isBroadcast ? "broadcast" : "comment"}`,
                }}
                size="narrow-or-short"
                title={`${words}${noteText}`}
                warns={left !== undefined}
                wraps={!chipOnOneLine}
              >
                <AgentControlName />
                {/* not stored prose: the dashboard's own word for why it gets none */}
                {noteText}
              </Chip>
            </AgentControl>
          );
        })}
      </CappedGroup>
      <div className="mt-2 flex flex-wrap items-center gap-2 narrow-or-short:order-2 narrow-or-short:mt-0">
        {/* The shared list's single pick of the modes, whose text box narrows them as the reader
            types; its trigger shows the mode the broadcast sends in. While `held` it is held by
            `aria-disabled`: it keeps the focus, opens on nothing, and a pick changes no mode. */}
        <MultiSelect
          ariaDisabled={held}
          emptyMessage="No mode matches that."
          label="Delivery mode"
          mode="single"
          onOpenChange={(next) => setModeListOpen(next && !held)}
          onPick={(picked) => {
            if (held) return;
            const next = deliveryMode(picked);
            // A pick of the mode the trigger shows changes nothing, as a select set to the value it
            // holds fires nothing: a restored broadcast stays the one refused, and a mode the
            // selection takes stays unpicked.
            if (next !== undefined && next !== delivery) onDelivery(next);
          }}
          open={modeListOpen}
          optionLabel={capabilityLabel}
          options={DELIVERY_CAPABILITIES}
          searchLabel="Search delivery modes"
          size="comfortable"
          triggerClassName={`rounded-control border text-left type-body ${inputClasses(true)}`}
          value={delivery}
        />
      </div>
      {children === undefined ? null : (
        <div className="mt-2 narrow-or-short:col-span-full narrow-or-short:mt-0">{children}</div>
      )}
      {/* The box is one grid cell of the short-screen layout, so the label the field wraps it
          in carries that placement and the box itself only its own size. */}
      <MentionField
        body={body}
        className="type-body narrow-or-short:mt-0 narrow-or-short:max-h-32 narrow-or-short:min-h-16! narrow-or-short:field-sizing-content short:max-h-16"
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
        rows={3}
        writing={dispatchWritingBox("broadcast", isBroadcast ? "broadcast" : "comment")}
      />
      {notice}
      <RefusableButton
        busy={held ? "Sending…" : undefined}
        className="mt-2 narrow-or-short:order-2 narrow-or-short:col-start-3 narrow-or-short:mt-0 narrow-or-short:justify-self-end short:col-start-4"
        describedBy={sendState.notice === null || sendState.refusalOnNotice ? undefined : noticeId}
        onPress={send}
        refusal={refusal}
        refusalShownBy={sendState.refusalOnNotice ? noticeId : undefined}
      >
        {sendState.label}
      </RefusableButton>
    </section>
  );
}
