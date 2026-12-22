import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { type ReactNode, type Ref, useId, useRef, useState } from "react";

import type { Agent } from "../../api/types";
import { CappedGroup, LAYOUT_GROUP_MAX } from "../../components/CappedGroup";
import { Chip } from "../../components/Chip";
import { heldPress } from "../../components/held-press";
import { RefusableButton } from "../../components/RefusableButton";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useFootInset } from "../../hooks/useFootInset";
import {
  borderDefault,
  card,
  dangerText,
  textMutedOnSurface,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { AgentName, AgentParts, useAgentText } from "../refs/AgentName";
import { NARROW_OR_SHORT_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import {
  type BroadcastPlan,
  type BroadcastSendState,
  broadcastSendState,
  type ComposedBroadcast,
} from "./broadcast-plan";
import type { BroadcastSend } from "./broadcast-queue";

/** The composer's one notice slot: the recipient limit or the exclusions, one at a time. In the
 *  compact grid it sits beside Send on a narrow screen, three lines high, and is the third and
 *  last row on a short one, one line high; a longer notice scrolls up and down inside that height
 *  rather than being cut, so the composer keeps its height budget and a touch reader, who has no
 *  hover, reads every word of it: Send's refusal and its remedy among them. It wraps and never
 *  scrolls sideways. Every exclusion is also on the excluded agent's own chip, which says its
 *  reason in words. A refusal or an exclusion reads as a warning; the Not confirmed line alone
 *  does not. */
const composerLineLayout =
  "mt-2 text-sm narrow-or-short:order-2 narrow-or-short:col-start-1 narrow-or-short:mt-0 narrow-or-short:max-h-12 narrow-or-short:min-w-0 narrow-or-short:overflow-y-auto narrow-or-short:text-xs narrow-or-short:[overflow-wrap:anywhere] short:order-3 short:col-span-3 short:col-start-1 short:max-h-4";
const COMPACT_RECIPIENTS_SHOWN = 1;

/**
 * The broadcast a selection is waiting to become: one body, one mode, and one message per
 * recipient. The mode is the body's own: a leading `/btw` or `/aside` picks it, and a body with
 * neither goes as Send. Selection is what the human ticked, so a recipient that a later filter
 * hides is still listed here rather than silently dropped; every selected session is named,
 * including the ones this mode leaves out. It follows the list and sticks to the viewport's
 * bottom, so appearing costs no layout above the rows: the checkbox that summoned it stays under
 * the pointer. A long recipient list scrolls inside it rather than growing it past half the screen.
 * Send hands the request to its host (`mode.onSend`) at the press: `composed`, which
 * `composedBroadcast` decides - the restored request word for word while one is kept, else the
 * live plan under the composition's key - with the plan the composer shows for it, so a session
 * that has come back since a refused send is shown as not in the request being re-sent. A
 * selected session the agent list could not vouch for (`unchecked`: missing from a list that is
 * not current) keeps its place in the send, and its chip says its state is unknown, not gone.
 *
 * Its groups, in this order: Heading ("Broadcast to N of M selected"), Recipients (the chosen
 * agents: ten, then "+N"), Message, Notice (the one line: the limit,
 * the Excluded line, the Not confirmed line) and Send. On a wide screen each is a line of its own.
 * On a narrow or short screen (`narrow-or-short`, styles.css) the composer is a compact grid, so
 * it takes about a third of a phone screen: the heading on one line, the recipients on one line
 * (the first chip, its name and reason on one line that ends in an ellipsis with the whole as its
 * title, then "+N" for the rest; the notice names every excluded and not confirmed recipient
 * whole), the message sized to its text (`field-sizing`) from two rows up to `max-h-32`, and
 * Notice and Send on one line. A short screen (a phone in landscape) folds that into three rows -
 * heading beside the recipients, then the message beside Send, then the Notice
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
  fieldRef,
  held = false,
  issuePicker,
  mode,
  onBody,
  onChosenOpen,
  pageFoot = false,
  selected,
  onDeselect,
}: {
  agents: readonly Agent[];
  body: string;
  /** Whether the reader opened the recipients past their "+N"; the page holds it. */
  chosenOpen?: boolean;
  /** The host's handle on the message box (`BroadcastComposition.field`). */
  fieldRef?: Ref<MentionFieldHandle | null>;
  /** Holds Send by `aria-disabled` while the host's send is out, rather than disabling it, so the
   *  button the reader pressed keeps the focus (`RefusableButton`'s `busy`); the message box and
   *  the recipients' chips are held with it, so what is shown is what went out. */
  held?: boolean;
  /** The Inbox's optional issue picker; the Agents page does not show it. */
  issuePicker?: ReactNode;
  mode:
    | {
        kind: "broadcast";
        composed: ComposedBroadcast;
        onSend: (send: BroadcastSend, plan: BroadcastPlan) => void;
      }
    | {
        kind: "comment";
        issueKey: string;
        limitRefusal: string | null;
        onSend: () => void;
      };
  onBody: (body: string) => void;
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
  const [ownChosenOpen, setOwnChosenOpen] = useState(false);
  const chosenOpen = pageChosenOpen ?? ownChosenOpen;
  // Refusal parts name only excluded selections; every selected session is named below.
  const text = useAgentText(selected);
  // The server counts the `session_ids` it is sent - these recipients - against the shared limit
  // and refuses a send over it; saying so before Send saves the round trip. The notice line is
  // Send's reason when it refuses for the limit or for nobody to reach; otherwise it still bears
  // on the send, so Send is described by it.
  const limitRefusal = isBroadcast ? null : mode.limitRefusal;
  const limitNotice = limitRefusal === null ? null : [limitRefusal];
  const sendState: BroadcastSendState =
    plan !== undefined && mode.kind === "broadcast"
      ? broadcastSendState(plan, mode.composed.input.delivery, mode.composed.input.body)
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
        { input: mode.composed.input, key: mode.composed.key, selected: [...selected] },
        mode.composed.plan
      );
    }
  };
  // On a narrow or short screen this section is what sticks to the foot of the page's scroll
  // (`BroadcastFoot` has no box there), in the foot's page layer (`hooks/useFootInset.ts` lists
  // the foot's layers and the elements in each). Elsewhere that wrapper holds it and sticks
  // instead, and the wrapper's band holds the section's, so the section's band changes no inset
  // and no ceiling there: it registers on every screen.
  const sectionRef = useRef<HTMLElement>(null);
  useFootInset(sectionRef, pageFoot, "page");
  const compact = useMediaQuery(NARROW_OR_SHORT_VIEWPORT_QUERY);
  // The notice is a warning when it refuses Send or names an excluded agent; a notice that is
  // only the Not confirmed line is context.
  const noticeWarns = sendState.refusalOnNotice || hasExclusions;
  // On a narrow or short screen the notice slot scrolls, and Firefox makes a box that scrolls a
  // Tab stop of its own, as every engine does for one that holds no control. A line that names an
  // agent takes no stop (-1): each agent it names is a link (`AgentName`), the Tab stop that
  // brings that part of the line into view, and the arrow keys scroll the line from it. A line of
  // words alone, as the recipient limit's is, keeps the stop, the one way a keyboard reader
  // scrolls it, as a region named for what it holds. The name is on a box around the words and
  // never on the words `noticeId` names, which describe Send: named, they would be read as their
  // name in place of their words.
  const noticeNamesAgent = sendState.notice?.some((part) => typeof part !== "string") === true;
  const noticeClass = `${composerLineLayout} ${noticeWarns ? dangerText : textMutedOnSurface}`;
  const notice =
    sendState.notice === null ? null : noticeNamesAgent ? (
      <p className={noticeClass} id={noticeId} tabIndex={-1}>
        <AgentParts parts={sendState.notice} />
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
      className={`max-h-[50vh] overflow-y-auto rounded-xl border p-3 narrow-or-short:sticky narrow-or-short:bottom-0 narrow-or-short:z-10 narrow-or-short:mt-3 narrow-or-short:grid narrow-or-short:grid-cols-[minmax(0,1fr)_auto] narrow-or-short:items-center narrow-or-short:gap-2 short:grid-cols-[auto_minmax(0,1fr)_auto] ${card} ${borderDefault}`}
      ref={sectionRef}
    >
      <h2
        className={`text-sm font-semibold narrow-or-short:col-span-full narrow-or-short:truncate short:col-span-1 ${textPrimaryOnCanvas}`}
        title={heading}
      >
        {heading}
      </h2>
      <CappedGroup
        className="mt-2 flex flex-wrap items-center gap-2 narrow-or-short:col-span-full narrow-or-short:mt-0 short:col-span-2 [&>li]:min-w-0 [&>li]:max-w-full"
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
            <AgentName
              className="flex min-w-0 max-w-full items-center"
              control={(name) => (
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
                  {name}
                  {/* not stored prose: the dashboard's own word for why it gets none */}
                  {noteText}
                </Chip>
              )}
              key={sessionID}
              kind="control"
              sessionId={sessionID}
              storedTitle={agent?.title}
            />
          );
        })}
      </CappedGroup>
      {issuePicker === undefined ? null : (
        <div className="mt-2 narrow-or-short:col-span-full narrow-or-short:mt-0">{issuePicker}</div>
      )}
      {/* The box is one grid cell of the short-screen layout, so the label the field wraps it
          in carries that placement and the box itself only its own size. */}
      <MentionField
        body={body}
        className="text-sm narrow-or-short:mt-0 narrow-or-short:max-h-32 narrow-or-short:min-h-16! narrow-or-short:field-sizing-content short:max-h-16"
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
        rows={3}
        writing={dispatchWritingBox("broadcast", isBroadcast ? "broadcast" : "comment")}
      />
      {notice}
      <RefusableButton
        busy={held ? "Sending…" : undefined}
        className="mt-2 narrow-or-short:order-2 narrow-or-short:col-start-2 narrow-or-short:mt-0 narrow-or-short:justify-self-end short:col-start-3"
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
