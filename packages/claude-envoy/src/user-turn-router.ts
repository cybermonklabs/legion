// Where a person's message from Dispatch's Agents page goes (INFRA-1026).
//
// Every inbound frame used to become one rendered card naming its sender. A frame that is a
// person's own direct message to this session becomes the session's own user turn instead, and a
// `/` message runs as the command it is, a pick sets what it names, and a BTW is answered off to
// the side. Everything else still arrives as the card, which is the delivery.
//
// The accept step is the security of all of it, and it is one step both Envoy plugins take:
// `acceptUserTurn` in `@legion/pi-shared/accept-user-turn`, which the Oh My Pi plugin
// (`acceptedUserTurn`, `packages/pi-envoy/extensions/envoy.ts`) calls too, so a fix to the rule
// lands in both. The order of its steps - and why the attempt is recorded before Dispatch is
// asked, a 404 included - is stated there. What this host puts into it: its own record of
// handled attempts (`./user-turn-state`, a file that outlives the process), the session's
// Dispatch bounded by `ACCEPT_TIMEOUT_MS`, the session id a `/clear` moves, and these warnings.
// The listener takes an envelope's source from whoever publishes it and every session on the
// bus holds that token, so a frame saying a person wrote it proves nothing: what makes a turn
// is Dispatch recording that this session accepted that very attempt, and what it injects is
// the body Dispatch answers with, never the frame's own text.
import { comparableLines } from "@legion/contracts"
import { mayHaveReachedServer } from "@legion/contracts/http-status"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "@legion/envoy-client/dispatch-http"
import { pictureAddresses } from "@legion/envoy-client/dispatch-pictures"
import { messageFor } from "@legion/envoy-client/errors"
import { type AcceptedUserTurnDelivery, acceptUserTurn } from "@legion/pi-shared/accept-user-turn"
import { withDeliveredPictures } from "@legion/pi-shared/delivery-pictures"
import {
  type AcceptedUserTurn,
  handledAttemptKey,
  INTERRUPTED_COMMAND_REPLY,
  MOVED_COMMAND_REFUSAL,
  typedInputReply,
} from "@legion/pi-shared/dispatch-user-turn"
import type { ContentBlock } from "@legion/pi-shared/pi-types"
import type { ModContentBlock, ModEffort, ModEvent } from "../hooks/mod-protocol"
import { CLAUDE_EFFORT_LEVELS, CLAUDE_PROVIDER } from "./agent-stream-claude"
import { rememberBounded } from "./bounded-set"
import type { ModSession } from "./mod-session"
import type { UserTurnState } from "./user-turn-state"

/**
 * How long a person's direct message waits on Dispatch's acceptance before it arrives as a card
 * instead, as the Oh My Pi plugin bounds the same call: the frames reach this session one at a
 * time, so a hung Dispatch must not hold every message behind this one.
 */
const ACCEPT_TIMEOUT_MS = 10_000

const PICTURES_TIMEOUT_MS = 20_000

/**
 * How long a command runs before the person is told it is still running. Deliberately below the
 * 30 seconds the Agents page waits for a pick's answer (`SWITCH_ANSWER_DEADLINE_MS` in
 * `packages/dispatch/web/src/features/agent-view/use-session-switch.ts`), so a person learns why
 * the answer is late before the page stops waiting for it.
 */
const COMMAND_WAITING_MS = 10_000

/** The most messages whose row of the conversation has not arrived yet. A person's messages are
 *  delivered one at a time and the row follows within a moment; this is the bound that keeps a
 *  message whose row never came from being matched against a much later one. */
const AWAITED_ROWS_MAX = 16

/** The most answered deliveries this session remembers, so a second answer to one asks Dispatch
 *  to post it. A delivery is answered twice at most, within one command's run, and messages are
 *  delivered one at a time; this is the bound that keeps the record from growing for the
 *  session's life. */
const ANSWERED_DELIVERIES_MAX = 64

export function commandStillRunning(command: string): string {
  return `${command} is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.`
}

/**
 * What a person is told when the command they sent printed nothing at all, so a Send is never
 * met with silence.
 *
 * `typedInputReply` answers undefined for an empty output, and that helper is the Oh My Pi
 * plugin's too (`packages/pi-shared/src/dispatch-user-turn.ts`), so the line is written here
 * rather than there.
 */
export function commandPrintedNothing(command: string): string {
  return `${command} ran in this session and printed nothing.`
}

export function modelPicked(model: string): string {
  return `The session's model is now ${model}.`
}

export function thinkingPicked(effort: ModEffort): string {
  return `The session's thinking level is now ${effort}.`
}

/** What stderr says of an accept of message `messageId` Dispatch recorded and gave no copy of its
 *  answer for (`DispatchWriteLandedError`): the attempt is spent as this session's, and the
 *  stored body a turn is made of is not in hand. Every host of this package says it in these
 *  words (`./codex/codex-user-turns`). */
export function acceptLanded(messageId: string, error: DispatchWriteLandedError): string {
  return `Dispatch recorded this session's accept of message ${messageId} and gave no copy of its answer (${error.message}), so no turn follows; it arrives as a card`
}

/** Whether a post that ended in `error` may or may not have been posted: it ended with no
 *  definitive answer while an attempt of it may have reached Dispatch
 *  (`DispatchWriteUnsettledError`: an earlier attempt got a 5xx or a 408 or failed in transport,
 *  or the last was cut off for silence or by the deadline), or on a status after which the request
 *  may have reached Dispatch (`mayHaveReachedServer`: a 5xx or a 408, a gateway's included), which
 *  can follow a write Dispatch committed. The Dispatch client's keyed POST, which every host's
 *  reply goes through, already ends a 5xx or a 408 as `DispatchWriteUnsettledError`
 *  (`answerEvent`'s `may-have-run`), so the second test holds for such an error that reaches here
 *  unclassified. Dispatch's other 4xx, and an error raised before anything was sent, say it was
 *  not posted. */
function mayHaveBeenPosted(error: unknown): boolean {
  return (
    error instanceof DispatchWriteUnsettledError ||
    (error instanceof DispatchServiceError && mayHaveReachedServer(error.status))
  )
}

export function replyWarning(messageId: string, error: unknown): string {
  if (error instanceof DispatchWriteLandedError) {
    return `a reply to message ${messageId} landed on Dispatch, which gave no copy of its answer — ${error.message}`
  }
  if (mayHaveBeenPosted(error)) {
    return `a reply to message ${messageId} may or may not have been posted — ${messageFor(error)}`
  }
  return `a reply to message ${messageId} was not posted — ${messageFor(error)}`
}

/** What stderr says of a BTW answer to message `messageId` whose post ended in `error`. One
 *  Dispatch made and gave no copy of its answer for (`DispatchWriteLandedError`) answered the
 *  attempt, so no error reply follows it; one that may have landed (`mayHaveBeenPosted`: a
 *  `DispatchWriteUnsettledError`, a 5xx or a 408) may or may not have been posted, and the line
 *  says so; any other was not posted, whether Dispatch refused it or it never reached Dispatch, and
 *  the error's message says which. */
export function btwAnswerWarning(messageId: string, error: unknown): string {
  if (error instanceof DispatchWriteLandedError) {
    return `a BTW answer to message ${messageId} landed on Dispatch, which gave no copy of its answer — ${error.message}`
  }
  if (mayHaveBeenPosted(error)) {
    return `a BTW answer to message ${messageId} may or may not have been posted — ${messageFor(error)}`
  }
  return `a BTW answer to message ${messageId} was not posted — ${messageFor(error)}`
}

/** Answers a BTW on Dispatch with what `ask` makes of its body, and returns without waiting for
 *  it, so the frame is answered at once. A question `ask` could not answer, and an answer whose
 *  post Dispatch refused or that never reached it, is answered with the error that stopped it,
 *  and that error reply is all that is said of it. A reply Dispatch made and gave no copy of its
 *  answer for (`DispatchWriteLandedError`) answered the attempt, so no error reply follows it.
 *  Stderr gets a line (`btwAnswerWarning`) only where the last post made for the BTW ended in an
 *  error: that landed reply, or an error reply that failed too. Every host of this package
 *  answers a BTW through it (`./codex/codex-user-turns`). */
export function answerBtw(
  delivery: DispatchDelivery,
  ask: (question: string) => Promise<string>,
  reply: (
    delivery: DispatchDelivery,
    result: { readonly body?: string; readonly error?: string },
  ) => Promise<void>,
  warn: (text: string) => void,
): void {
  void (async () => {
    try {
      await reply(delivery, { body: await ask(delivery.body) })
    } catch (error) {
      if (error instanceof DispatchWriteLandedError) throw error
      await reply(delivery, { error: messageFor(error) })
    }
  })().catch((error: unknown) => {
    warn(btwAnswerWarning(delivery.id, error))
  })
}

/** A message whose row of the conversation has not arrived yet: the person's own words, which
 *  is what the row will say, and the Dispatch message that row is. A `/` message has no such
 *  row - the only row it writes is the one Claude Code echoes the command it ran in, which the
 *  live view draws nothing of (`./agent-stream-claude`, `runsCommandRow`). */
interface AwaitedRow {
  readonly body: string
  readonly messageId: string
  readonly written?: () => Promise<void>
}

export interface UserTurnRouterOptions {
  /** This session as Dispatch knows it: the actor the accept names, and the author of its
   *  replies. Read at each use, since a `/clear` moves it. */
  readonly sessionId: () => string
  readonly state: UserTurnState
  readonly session: ModSession
  /** The session's Dispatch for one request, with `ms` to answer; undefined when Dispatch is not
   *  configured, and a rejection when its configuration cannot be read. */
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  /** Answers a delivery on Dispatch: the reply the person reads, or the error that stopped it.
   *  `followUp` is the ask that Dispatch post this answer although the attempt is already
   *  answered, which every answer to a delivery after the first carries (`post`). */
  readonly reply: (
    delivery: DispatchDelivery,
    result: {
      readonly body?: string
      readonly error?: string
      readonly followUp?: boolean
    },
  ) => Promise<void>
  /**
   * Where a person's own message goes in a Legion pane: the bridge's inbox, which makes it a user
   * turn (`./legion-inbox`). Undefined in a terminal session, where it goes to the mod.
   */
  readonly inbox?: (input: {
    readonly content: string
    readonly blocks?: readonly ModContentBlock[]
    readonly eventId?: string
  }) => Promise<void>
  /** Refreshes the live view's settings frame, so the header already shows a pick's new value
   *  when the reply naming it arrives. */
  readonly refreshSettings: () => void
  /** Tells the live view the effort a thinking pick put in force. Claude Code reports an effort
   *  only on a request's own `turn.step`, so a refresh alone leaves the header on the level the
   *  session ran at before the pick until its next turn. */
  readonly effortPicked: (effort: ModEffort) => void
  /** Where a failure that must not stop the session is written. */
  readonly warn: (text: string) => void
  readonly commandWaitingMs?: number
}

export type PreparedUserTurn =
  | { readonly acceptedKind: "command"; readonly handoff: () => void }
  | {
      readonly acceptedKind?: "plain"
      readonly unconfirmedWrite?: boolean
      readonly handoff: () => void | Promise<void>
    }

export interface UserTurnRouter {
  recover?(): Promise<void>
  readonly commandRefusal?: string
  /**
   * Prepares the frame without handing anything to the host. Undefined keeps its card.
   * `handoff` runs in delivery order and throws if the host cannot take the frame.
   * `acceptedKind` identifies a Dispatch-confirmed Send or Aside as plain text or a slash command.
   * The channel uses it to record commands and decide what to reply when the relay closes.
   * Check the recipient before accepting. For commands the channel guards the handoff itself;
   * for other frames, call `startHandoff` after any reads and just before starting host work.
   */
  prepare(
    rendered: RenderInboundResult,
    checkRecipient: () => void,
    startHandoff: () => void,
  ): Promise<PreparedUserTurn | undefined>
  /** Takes one of the mod's events, to recognise the row each delivered message turned out to
   *  be, which tags that row on the live view's frames. */
  observe(event: ModEvent): void
}

/** The text a row's content holds, so a row can be recognised by the message it carries: its text
 *  blocks alone, since a picture crosses as an image block that carries no text of its own. */
function rowText(content: readonly ModContentBlock[]): string {
  const pieces: string[] = []
  for (const block of content) {
    const text = block["text"]
    if (block.type === "text" && typeof text === "string") pieces.push(text)
  }
  return pieces.join("\n")
}

/** A delivery's content as Claude Code's own blocks: the text, and one image block per picture,
 *  as the Messages API shapes them (`@legion/pi-shared/delivery-pictures` answers an Oh My Pi
 *  host's blocks, whose images carry their bytes and type under other names). */
export function claudeContentBlocks(content: string | readonly ContentBlock[]): ModContentBlock[] {
  if (typeof content === "string") return [{ type: "text", text: content }]
  return content.map((block) =>
    block.type === "text"
      ? { type: "text", text: block.text }
      : {
          type: "image",
          source: { type: "base64", media_type: block.mimeType, data: block.data },
        },
  )
}

/** The effort a `/effort` pick names: one of the levels the view offers, or a number for a model
 *  that takes one; undefined for anything else, which runs as the command it is. */
function pickedEffort(value: string): ModEffort | undefined {
  const named = CLAUDE_EFFORT_LEVELS.find((level) => level === value)
  if (named !== undefined) return named
  const number = Number(value)
  return value !== "" && Number.isFinite(number) ? number : undefined
}

export function createUserTurnRouter(options: UserTurnRouterOptions): UserTurnRouter {
  const { reply, session, state, warn } = options
  const inPane = options.inbox !== undefined
  const waitingMs = options.commandWaitingMs ?? COMMAND_WAITING_MS
  /** The pictures this session has been shown, so one is sent once (`withDeliveredPictures`). */
  const shownPictures = new Set<string>()
  const awaited: AwaitedRow[] = []
  /** The deliveries this session has already answered, oldest first: every answer after the
   *  first has to ask Dispatch to post it (`post`). */
  const answered = new Set<string>()

  /** Expects the row a message is about to become, so the row is recorded as that message as soon
   *  as the session reports it - which it may do before the call that delivered it answers. */
  const expectRow = (body: string, messageId: string, written?: () => Promise<void>): void => {
    awaited.push({ body, messageId, ...(written === undefined ? {} : { written }) })
    while (awaited.length > AWAITED_ROWS_MAX) awaited.shift()
  }

  const record = (row: string, messageId: string): void => {
    state.delivered(row, messageId).catch((error: unknown) => {
      warn(
        `could not record which Dispatch message a row of this session is — ${messageFor(error)}`,
      )
    })
  }

  const accepted = (
    rendered: RenderInboundResult,
    checkRecipient: () => void,
  ): Promise<AcceptedUserTurnDelivery | undefined> =>
    acceptUserTurn({
      actorId: options.sessionId(),
      checkRecipient,
      dispatch: () => options.dispatch(ACCEPT_TIMEOUT_MS),
      handle: state.handle,
      handled: state.handled,
      rendered,
      recoverHandled:
        rendered.delivery !== undefined &&
        state.canRecover(handledAttemptKey(rendered.delivery.id, rendered.delivery.attempt)),
      receiptMode: state.receiptMode,
      warn: (refusal) => {
        const { delivery } = refusal
        if (refusal.reason === "handled") {
          warn(
            `a frame names the Dispatch attempt ${delivery.attempt} of message ${delivery.id}, which this session has already delivered; it arrives as a card`,
          )
          return
        }
        if (refusal.reason === "no-body") {
          warn(
            `Dispatch accepted message ${delivery.id} without the stored body to inject; it arrives as a card`,
          )
          return
        }
        if (refusal.reason === "landed") {
          warn(acceptLanded(delivery.id, refusal.error))
          return
        }
        warn(
          `Dispatch did not accept message ${delivery.id} as this session's turn (${messageFor(refusal.error)}); it arrives as a card`,
        )
      },
    })

  /** The person's message, as the session's own: a row of the turn running, or the prompt of a
   *  new one. Throws when the session could not take it, so the frame is sent again - which is
   *  why `eventId`, the frame's own Envoy event id, goes with it: the mod writes one event id
   *  once, so the copy Envoy sends next, which arrives as a card because this attempt is spent,
   *  is answered with the row this write left and the person's words reach the model one time
   *  (`./mod-session`, `../hooks/mod-writer.ts`, `writeOnce`). */
  const inject = async (
    delivery: DispatchDelivery,
    turn: AcceptedUserTurn,
    eventId: string | undefined,
    startHandoff: () => void,
    written?: () => Promise<void>,
  ): Promise<void> => {
    const pictures = await withDeliveredPictures(
      turn.body,
      pictureAddresses(turn.body),
      () => options.dispatch(PICTURES_TIMEOUT_MS),
      false,
      shownPictures,
    )
    startHandoff()
    const blocks = claudeContentBlocks(pictures.content)
    // Expected before the message is handed over: the session reports the row as an event of its
    // own, which can reach this process before the call that delivered it answers.
    expectRow(turn.body, turn.messageId, written)
    if (!inPane) {
      const row = await session.deliver({
        content: blocks,
        ...(eventId === undefined ? {} : { eventId }),
        // The prompt at a row the turn never read carries both: the person's own words, and
        // which Dispatch message they are (`unreadRowPrompt`, `./mod-session`).
        messageId: turn.messageId,
        text: turn.body,
        // A prompt the session dropped is the one failure this path answers on Dispatch rather
        // than throwing: the person's own words were refused, and Dispatch is where they wait
        // (`deliver`, `./mod-session`).
        failed: (error) => {
          void answer(delivery, typedInputReply(turn.body, { error: messageFor(error) }))
        },
      })
      if (row !== undefined) {
        record(row, turn.messageId)
        await written?.()
      }
    } else {
      await options.inbox({
        content: turn.body,
        eventId: turn.messageId,
        ...(blocks.length > 1 ? { blocks } : {}),
      })
      await written?.()
    }
    for (const address of pictures.shown) shownPictures.add(address)
  }

  /**
   * Posts one answer to a delivery, and asks Dispatch to post it when this session has answered
   * that delivery before. Dispatch settles a delivery attempt with the first reply it takes and
   * answers a later POST to the same attempt by handing the stored reply back, posting nothing
   * unless the request asks for a follow-up (`replyAfterAnswer`,
   * `packages/envoy/internal/dispatch/api/message_delivery.go`) - so without the ask the output
   * a waiting reply promised never reaches the person. The ask is decided before the post is
   * awaited, so a waiting reply and the output racing it cannot both be the first.
   */
  const post = async (
    delivery: DispatchDelivery,
    result: { readonly body?: string; readonly error?: string },
  ): Promise<void> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    const followUp = answered.has(key)
    if (!followUp) {
      // A reply Dispatch refused leaves the attempt unsettled, and a follow-up on an unsettled
      // attempt is inserted as the first reply anyway, so the record is kept either way.
      rememberBounded(answered, key, ANSWERED_DELIVERIES_MAX)
    }
    await reply(delivery, { ...result, followUp })
  }

  /** Posts one reply to a delivery, naming on stderr how it ended (`replyWarning`): posted, where
   *  Dispatch made it and gave no copy of its answer (`DispatchWriteLandedError`), and the error's
   *  message says what was made; may or may not have been posted, where `mayHaveBeenPosted` says
   *  an attempt may have reached Dispatch; and not posted otherwise, which Dispatch refused or
   *  never received. */
  const answer = async (delivery: DispatchDelivery, body: string | undefined): Promise<void> => {
    if (body === undefined) return
    await post(delivery, { body }).catch((error: unknown) => {
      warn(replyWarning(delivery.id, error))
    })
  }

  /**
   * A person's pick of a model, which is their own `/model` message. Nothing of the run is
   * expected back as a row: Claude Code echoes the command it ran - `/model haiku` for the
   * `/model anthropic/haiku` the person sent, measured live on 2.1.310 (INFRA-1026) - and the
   * live view draws no row of a run of this session's at all, so their own line reaches the
   * page as the message Dispatch stored and nothing beside it.
   */
  const pickModel = async (value: string): Promise<string> => {
    const model = value.startsWith(`${CLAUDE_PROVIDER}/`)
      ? value.slice(CLAUDE_PROVIDER.length + 1)
      : value
    // A pane's Claude Code runs in print mode, where the model is the command's to change; a
    // terminal session's is a `/config` row.
    if (inPane) {
      await session.runCommand("model", model)
      return modelPicked(`${CLAUDE_PROVIDER}/${model}`)
    }
    const stored = await session.setModel(model)
    return modelPicked(`${CLAUDE_PROVIDER}/${String(stored)}`)
  }

  /**
   * A `/` message: a pick of the model or the thinking level, or the command itself. Its output
   * is the reply; a command still running after `waitingMs` is answered twice, the waiting reply
   * first.
   */
  const runTyped = async (delivery: DispatchDelivery, body: string): Promise<void> => {
    const typed = /^\/(\S+)/.exec(body)
    const name = typed?.[1] ?? ""
    const value = body.slice(typed?.[0].length ?? 0).trim()
    const effort = name === "effort" ? pickedEffort(value) : undefined
    if (!session.connected()) {
      await answer(
        delivery,
        typedInputReply(body, { error: "this session has no link to Claude Code" }),
      )
      return
    }
    let running = true
    const waiting = setTimeout(() => {
      if (!running) return
      void answer(
        delivery,
        typedInputReply(body, {
          handled: "command",
          output: commandStillRunning(`/${name}`),
        }),
      )
    }, waitingMs)
    waiting.unref()
    let said: string | undefined
    try {
      if (name === "model" && value !== "") said = await pickModel(value)
      else if (effort !== undefined) {
        const inForce = (await session.setEffort(effort)) ?? effort
        // The mod puts this effort on every later request from here on, so the header can say
        // so now rather than at the session's next turn.
        options.effortPicked(inForce)
        said = thinkingPicked(inForce)
      } else {
        // The person sees this command once, as the message Dispatch stored: the row Claude
        // Code echoes the run in is drawn nowhere (`pickModel`), so no row is expected for it.
        const output = await session.runCommand(name, value)
        // A command that printed nothing is answered all the same: `typedInputReply` has
        // nothing to say for an empty output, and silence is what the person was left with.
        const printed = typedInputReply(body, { handled: "command", output })
        said = printed ?? commandPrintedNothing(`/${name}`)
      }
    } catch (error) {
      said = typedInputReply(body, { error: messageFor(error) })
    } finally {
      running = false
      clearTimeout(waiting)
    }
    // A pick has run by now: the header shows its new value before the reply that names it
    // reaches the page.
    options.refreshSettings()
    await answer(delivery, said)
  }

  /** A BTW: one question of the model with the conversation as its context, answered on Dispatch.
   *  It adds nothing to the conversation, and the frame is answered without waiting for it. Its
   *  answer never asks for a follow-up: a BTW is answered one time, and the rule that a frame
   *  this session is handed twice posts no second answer is what Dispatch leans on for it
   *  (`replyAfterAnswer`, `packages/envoy/internal/dispatch/api/message_delivery.go`), since
   *  nothing here guards a redelivered BTW and the fork would answer it afresh. A session with
   *  no link to Claude Code cannot ask the model, which is the error its BTW is answered with
   *  (`answerBtw`). */
  const runBtw = (delivery: DispatchDelivery): void => {
    answerBtw(
      delivery,
      async (question) => {
        if (!session.connected()) throw new Error("this session has no link to Claude Code")
        return session.fork(question)
      },
      reply,
      warn,
    )
  }

  return {
    async recover() {
      await recoverCommandReplies(options)
      for (const key of state.receiptAttempts()) {
        // An accepted or queued prompt is not proof that Claude wrote it.
        if (!state.nativeWritten(key)) continue
        const split = key.lastIndexOf("#")
        const id = key.slice(0, split)
        const attempt = Number(key.slice(split + 1))
        if (split < 1 || !Number.isSafeInteger(attempt) || attempt < 1) continue
        try {
          await state.settleNativeWrite(key, async () => {
            const client = await options.dispatch(ACCEPT_TIMEOUT_MS)
            if (client === undefined)
              throw new Error("Dispatch is not configured for the write receipt")
            const actor = { actor: { id: options.sessionId(), kind: "session" as const } }
            const answer = await client.acceptMessageDelivery(
              id,
              attempt,
              actor,
              undefined,
              "recover",
            )
            if (answer.message_id !== id) throw new Error("recovery answered for another message")
            if (answer.write_receipt == null) {
              await state.receiptMode(key, false)
              return
            }
            if (
              answer.answered === true ||
              answer.reply_id != null ||
              answer.write_receipt === "written"
            )
              return
            await client.acceptMessageDelivery(id, attempt, actor, undefined, "written")
          })
        } catch (error) {
          if (
            error instanceof DispatchServiceError &&
            error.fromDispatch &&
            error.code === "ACCEPT_ALREADY_ACCEPTED"
          ) {
            await state.receiptMode(key, false)
            continue
          }
          warn(`could not recover Claude message ${id}: ${messageFor(error)}`)
        }
      }
    },
    async prepare(rendered, checkRecipient, startHandoff) {
      const btw = rendered.delivery
      if (btw?.mode === "btw") {
        return {
          handoff: () => {
            startHandoff()
            runBtw(btw)
          },
        }
      }
      const accept = await accepted(rendered, checkRecipient)
      if (accept === undefined) return undefined
      const { delivery, turn } = accept
      if (accept.answered === true || accept.alreadyWritten === true) {
        await state.confirmReceipt(handledAttemptKey(delivery.id, delivery.attempt))
        return { handoff: startHandoff }
      }
      if (turn.body.startsWith("/")) {
        // The command starts in order but does not hold the queue until its reply.
        return {
          acceptedKind: "command",
          handoff: () => {
            void runTyped(delivery, turn.body).catch((error: unknown) => {
              warn(`a command from Dispatch failed — ${messageFor(error)}`)
            })
          },
        }
      }
      const key = handledAttemptKey(delivery.id, delivery.attempt)
      const receipt = accept.written
      const written =
        receipt === undefined ? undefined : () => state.settleNativeWrite(key, receipt)
      if (state.nativeWritten(key)) {
        await written?.()
        return { handoff: startHandoff }
      }
      return {
        acceptedKind: "plain",
        ...(accept.written === undefined ? {} : { unconfirmedWrite: true }),
        handoff: () => inject(delivery, turn, rendered.envelope?.event_id, startHandoff, written),
      }
    },
    observe(event) {
      // The Claude Code session was handed this event before the router was (`startAgentStream`,
      // `./envoy-channel-server`): its turn tracking must not depend on a router existing.
      if (event.kind !== "append" || awaited.length === 0) return
      const { message } = event
      if (message.type !== "user" && message.role !== "user") return
      // Every row is read as the text it carries. A command a person sent writes no row that
      // is theirs - Claude Code echoes the command it ran, in a row the live view draws
      // nothing of (`./agent-stream-claude`, `runsCommandRow`) - so nothing here waits for one
      // and nothing tags one.
      //
      // A row and a body are compared by the shared line rule (`comparableLines`,
      // `@legion/contracts`), each side joined back into one string to match on. A message
      // carrying a picture reaches the session as its text and one image block per picture
      // (`claudeContentBlocks`), and the row it becomes holds the text alone - either as the
      // person wrote it, markdown and all (measured on 2.1.310:
      // `/legion/scratch/tmp/i3-k5-pane/config/projects/-legion-scratch-tmp-i3-k5-pane-cwd/f376a3a9-6e75-461b-806b-22dea4e83ddf.jsonl:121`),
      // or with the markdown gone, as the live view measured it, since the picture is a block
      // of its own and no longer a word of the text. Taking the markdown off both sides
      // recognises the row either way, so the message is tagged with its Dispatch id and the
      // page shows it once. Both sides here are this session's own, which is why both are read
      // by the rule alone: the page reads a stored body by this same rule and so must not
      // drift from it, but it reads the streamed row - a frame any client of the bus can
      // publish - by a check of its own first (`turnSaysBody` and `rowLines`,
      // `packages/dispatch/web/src/features/agent-view/conversation.ts`).
      const said = comparableLines(rowText(message.content)).join("\n")
      const index = awaited.findIndex((row) => comparableLines(row.body).join("\n") === said)
      const row = awaited[index]
      if (row === undefined) return
      awaited.splice(index, 1)
      record(event.uuid, row.messageId)
      void row
        .written?.()
        .catch((error: unknown) => warn(`could not confirm a native write: ${messageFor(error)}`))
    },
  }
}

/** A restart retries missing command replies, never the command itself. Stored replies win. */
export async function recoverCommandReplies(
  options: Pick<UserTurnRouterOptions, "state" | "dispatch" | "sessionId" | "warn">,
  refusal?: string,
): Promise<void> {
  for (const [key, status] of options.state.unansweredCommands()) {
    const split = key.lastIndexOf("#")
    const id = key.slice(0, split)
    const attempt = Number(key.slice(split + 1))
    if (split < 1 || !Number.isSafeInteger(attempt) || attempt < 1) continue
    try {
      await options.state.settleCommand(key, async () => {
        const dispatch = await options.dispatch(ACCEPT_TIMEOUT_MS)
        if (dispatch === undefined) return false
        await dispatch.deliveryReply("message", id, {
          actor: { kind: "session", id: options.sessionId() },
          attempt,
          body:
            refusal ??
            (status === "interrupted" ? INTERRUPTED_COMMAND_REPLY : MOVED_COMMAND_REFUSAL),
        })
        return true
      })
    } catch (error) {
      options.warn(`could not recover a command reply: ${messageFor(error)}`)
    }
  }
}
