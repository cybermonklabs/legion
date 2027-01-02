import {
  type AgentStreamControlMessage,
  agentStreamFramesSubject,
  type TranscriptSources,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { type AgentStreamHistorySource, AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { AgentStreamChildren } from "@legion/pi-shared/agent-stream-children"
import { WorkHold } from "../agent-work"
import type { ChannelConnection } from "../channel-topics"
import { type ChildFollower, ChildFollowers } from "../child-followers"
import { controlSubscription } from "../control-subscription"
import { type CodexChildOptions, followCodexChild } from "./codex-child-rollouts"
import type { CodexRollout, RolloutRead } from "./codex-history"
import { CODEX_PROVIDER, codexRowDrawing } from "./codex-rows"
import { CodexSubagentRollouts } from "./codex-subagent-rollouts"
import { CodexToolFacts, codexCommandEnd, codexToolDescriber } from "./codex-tool-kinds"
import type { CodexTranscriptEvent } from "./codex-transcript"
import { CodexWork } from "./codex-work"

export interface CodexAgentStream {
  event(event: CodexTranscriptEvent, read?: RolloutRead, owner?: CodexRollout): void
  attachRollout(rollout: CodexRollout, codexHome?: string): () => void
  rebind(sessionId: string): void
  useConnection(connection: ChannelConnection): void
  stop(): void
}

export interface CodexAgentStreamOptions {
  readonly connection: ChannelConnection
  readonly sessionId: string
  readonly now?: () => number
  readonly warn?: (text: string) => void
  readonly admitted?: (session: string) => Promise<void>
  readonly liveView?: boolean
  readonly startedAt?: number
  readonly followChild?: (id: string, options: CodexChildOptions) => ChildFollower
  readonly transcriptSources: (session: string, rollout?: string) => TranscriptSources
}

export function startCodexAgentStream(options: CodexAgentStreamOptions): CodexAgentStream {
  const now = options.now ?? Date.now
  const warn =
    options.warn ?? ((text: string): void => void process.stderr.write(`envoy-channel: ${text}\n`))
  let session = options.sessionId
  let followed = 0
  const control = controlSubscription({
    connection: options.connection,
    session: () => session,
    ...(options.admitted === undefined ? {} : { admitted: options.admitted }),
    ...(options.liveView === undefined ? {} : { liveView: options.liveView }),
    warn,
    answer: answerControl,
    answered: (forSession) => publisher.publishWork(agentStreamFramesSubject(forSession)),
    history: async (request, forSession) => {
      if (!childPages.owns(request.before)) {
        const page = await publisher.history(forSession, request.before)
        return page === undefined ? undefined : JSON.stringify(page)
      }
      const asked = followed
      const page = await childPages.history(forSession, request.before)
      return page === undefined || asked !== followed ? undefined : JSON.stringify(page)
    },
  })
  const toolFacts = new CodexToolFacts()
  const publisher = new AgentStreamPublisher({
    describeTools: codexToolDescriber((callId) => toolFacts.get(callId)),
    now,
    publish: (subject, payload) => control.publish(subject, payload),
    transcriptSources: () => options.transcriptSources(session, rollout?.path),
  })
  const childRollouts = new CodexSubagentRollouts(warn, (path) =>
    options.transcriptSources(session, path),
  )
  const hostStarted = now()
  const processStarted = options.startedAt ?? hostStarted
  const childPages = new AgentStreamChildren({
    describeTools: childRollouts.describeTools,
    jobsGoneBefore: processStarted,
  })
  const childRecords = new Map<
    string,
    { readonly path: string; readonly source: AgentStreamHistorySource<unknown> }
  >()
  const hold = new WorkHold((plan, subagents, kept) => {
    const listed = new Set(subagents.map(({ id }) => id))
    for (const id of childRecords.keys()) if (!listed.has(id)) childRecords.delete(id)
    publisher.setPlan(framesSubject(), plan, kept)
    publisher.setSubagents(
      framesSubject(),
      subagents.map((subagent) => {
        const record = childRecords.get(subagent.id)
        return record === undefined
          ? subagent
          : { ...subagent, transcriptCursor: childPages.cursor(record.path, record.source) }
      }),
      kept,
    )
  })
  const work = new CodexWork({ publish: hold.publish, startedAt: processStarted })
  let children: ChildFollowers | undefined
  let firstRead: (() => void) | undefined
  let earlierEnded = false
  const childEvent = (id: string, event: CodexTranscriptEvent): void => {
    if (control.stopped) return
    try {
      work.child(id, event)
    } catch (error) {
      warn(`the live view could not read a subagent's turn — ${messageFor(error)}`)
    }
  }
  let rollout: CodexRollout | undefined

  const framesSubject = (): string => agentStreamFramesSubject(session)
  const endEarlier = (): void => {
    earlierEnded = true
    publisher.turnEnded(framesSubject())
    publisher.hostJobs(framesSubject(), () => [], true, processStarted)
  }
  const drawing = codexRowDrawing(
    (row, source, place) => {
      const position = place === undefined ? undefined : { at: place }
      if (!publisher.record(framesSubject(), row.message, false, row.dispatchMessageId, position)) {
        return
      }
      rollout?.drawn(row, source)
    },
    () => publishSettings(),
    (nested) => toolFacts.nested(nested),
    (callId, resultAt) => {
      const end = codexCommandEnd(callId, toolFacts.get(callId), resultAt)
      if (end !== undefined) publisher.workEnded(framesSubject(), [end])
    },
  )

  const publishSettings = (): void => {
    const model = drawing.model()
    if (model === undefined) {
      publisher.setSettings(framesSubject(), { reported: false })
      return
    }
    const id = `${CODEX_PROVIDER}/${model}`
    publisher.setSettings(framesSubject(), {
      model: id,
      models: [id],
      reported: true,
      thinking: null,
    })
  }

  function answerControl(
    request: AgentStreamControlMessage,
    replying: boolean,
    forSession: string,
  ): string | undefined {
    const answer =
      request.type === "replay" && replying
        ? JSON.stringify(publisher.replay(forSession))
        : undefined
    const arming = !publisher.watched
    publisher.noteViewer()
    if (arming) publisher.publishState(agentStreamFramesSubject(forSession))
    return answer
  }
  control.start()
  publishSettings()
  work.publish()

  const forget = (): void => {
    children?.follow([])
    children = undefined
    firstRead = undefined
    earlierEnded = false
    drawing.forget()
    toolFacts.clear()
    childRecords.clear()
    childPages.clear()
    childRollouts.clear()
    rollout = undefined
    followed += 1
  }

  return {
    event(event, read, owner) {
      if (control.stopped || (owner !== undefined && owner !== rollout)) return
      if (!earlierEnded && "at" in event && event.at >= processStarted) endEarlier()
      try {
        work.event(event)
      } catch (error) {
        warn(`the live view could not read a work event — ${messageFor(error)}`)
      }
      if (firstRead === undefined) children?.follow(work.listed())
      toolFacts.event(event)
      drawing.event(event, read)
      if (event.kind === "turn-started" || event.kind === "turn-ended") {
        publisher.turnEnded(framesSubject())
      }
    },
    attachRollout(next, codexHome) {
      if (control.stopped) return () => undefined
      work.reset()
      hold.release()
      const read = hold.holdFirstRead()
      forget()
      firstRead = read
      publisher.resetConversation()
      if (codexHome !== undefined) {
        const follow = options.followChild ?? followCodexChild
        children = new ChildFollowers((id) => {
          let heard = false
          return follow(id, {
            event: (event) => {
              heard = true
              childEvent(id, event)
            },
            hold: () => {
              if (firstRead !== read) return () => undefined
              const release = hold.hold()
              return () => {
                if (!heard) work.unheard(id, hostStarted)
                release()
              }
            },
            home: codexHome,
            warn,
            found: (path) => {
              childRecords.set(id, { path, source: childRollouts.source(path) })
              work.publish()
            },
          })
        })
      }
      rollout = next
      publisher.attachHistory(session, next)
      publisher.publishSources(framesSubject())
      return () => {
        if (rollout !== next) return
        children?.follow(work.listed())
        firstRead = undefined
        if (!earlierEnded) endEarlier()
        read()
      }
    },
    rebind(next) {
      if (control.stopped || next === session) return
      work.stop(now())
      hold.release()
      session = next
      publisher.reset()
      forget()
      publishSettings()
      work.reset()
      control.moved()
    },
    useConnection(next) {
      control.useConnection(next)
    },
    stop() {
      if (!control.stopped) {
        work.stop(now())
        publisher.endWork(framesSubject())
        hold.release()
      }
      children?.follow([])
      toolFacts.clear()
      childRollouts.clear()
      childPages.clear()
      childRecords.clear()
      control.stop()
    },
  }
}
