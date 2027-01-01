import { ROLE_TOPIC_PREFIX } from "@legion/contracts"
import {
  createEnvoyClient,
  EnvoyApiError,
  type EnvoyClient,
  EnvoyUnansweredError,
  listenerRoleKey,
  type SetRoleInput,
  UNNAMED_HOLDER,
} from "@legion/envoy-client/transport"
import { executeEnvoyTool, startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { noInterest, recordingClient, sessionOptions, waitFor } from "./channel-session-harness"

export type RoleStep = "ask" | "answer" | "record" | "give back"

interface RoleClaim {
  readonly session: string
  readonly instance: string
}

export function roleListener(sessionID: string) {
  const claims = new Map<string, RoleClaim>()
  const registered = new Map<string, string>()
  const lapsed = new Set<string>()
  const hidden = new Set<string>()
  const silent = new Map<string, "unasked" | "answer lost">()
  const calls: string[] = []
  const cuts: PromiseWithResolvers<void>[] = []
  const epochs = new Map<string, number>()
  const named: string[] = []
  const late: (() => void)[] = []
  let granted = 0
  let failingGiveBacks = 0
  let lostGiveBacks = 0
  let registrations = 0
  let next: { readonly step: RoleStep; readonly role: string; reached(): void } | undefined

  const passes = async (step: RoleStep, role: string): Promise<void> => {
    if (next?.step !== step || next.role !== role) return
    const cut = Promise.withResolvers<void>()
    cuts.push(cut)
    next.reached()
    next = undefined
    await cut.promise
  }

  const otherProcessOf = (session: string, instance: string | undefined): string | undefined => {
    const holding = registered.get(session)
    return holding && instance && holding !== instance ? holding : undefined
  }

  const registerByClaim = (session: string): void => {
    registered.set(session, registered.get(session) ?? "")
  }

  const isRefused = (held: RoleClaim, input: SetRoleInput): boolean => {
    const { sessionID: session, soft, previousSessionID, clientInstanceID: instance = "" } = input
    const isOfOtherSession = soft === true && held.session !== session
    if (isOfOtherSession && held.session === previousSessionID) {
      const running = otherProcessOf(held.session, instance)
      return running !== undefined && !lapsed.has(running)
    }
    return !lapsed.has(held.instance) && (held.instance !== instance || isOfOtherSession)
  }

  const client: EnvoyClient = {
    ...createEnvoyClient({
      baseUrl: "http://envoy.test",
      fetch: () => Promise.reject(new Error("the stand-in listener does not serve this request")),
    }),
    ...recordingClient([], {
      subscribe: async (input) => {
        registrations += 1
        registered.set(input.sessionID, input.clientInstanceID ?? "")
        return noInterest(input.sessionID)
      },
      unregisterSession: async ({ sessionID: session, clientInstanceID: instance }) => {
        if (otherProcessOf(session, instance) === undefined) registered.delete(session)
      },
      setRole: async (input) => {
        const { sessionID: session, role, clientInstanceID: instance = "" } = input
        calls.push(`ask ${role}`)
        await passes("ask", role)
        if (silent.get(role) === "unasked") {
          throw new EnvoyUnansweredError("the listener did not answer")
        }
        registerByClaim(session)
        const key = listenerRoleKey(role)
        const held = claims.get(key)
        if (held !== undefined && isRefused(held, input)) {
          return {
            claimed: false,
            holder: hidden.has(held.session) ? UNNAMED_HOLDER : held.session,
          }
        }
        if (held?.session !== session || held.instance !== instance) {
          granted += 1
          epochs.set(key, granted)
        }
        const holderEpoch = epochs.get(key) ?? 0
        claims.set(key, { session, instance })
        if (silent.has(role)) throw new EnvoyUnansweredError("the listener did not answer")
        await passes("answer", role)
        return { claimed: true, interest: noInterest(session), warnings: [], holderEpoch }
      },
      unsubscribe: async ({
        sessionID: session,
        topics,
        clientInstanceID: instance,
        holderEpochs,
      }) => {
        for (const topic of topics) {
          if (!topic.startsWith(ROLE_TOPIC_PREFIX)) continue
          const role = topic.slice(ROLE_TOPIC_PREFIX.length)
          await passes("give back", role)
          calls.push(`give back ${role} of ${instance}`)
          named.push(`${role} ${holderEpochs?.[role]} of ${session}`)
          if (failingGiveBacks > 0) {
            failingGiveBacks -= 1
            throw new Error("the listener did not answer")
          }
          const free = (): void => {
            const key = listenerRoleKey(role)
            const held = claims.get(key)
            const stated = holderEpochs?.[role] ?? Number.POSITIVE_INFINITY
            if (stated < (epochs.get(key) ?? 0)) return
            if (held?.session === session && held.instance === instance) claims.delete(key)
          }
          if (lostGiveBacks > 0) {
            lostGiveBacks -= 1
            late.push(free)
            throw new EnvoyUnansweredError("the listener did not answer")
          }
          free()
        }
      },
      getRole: async (role) => {
        const held = claims.get(listenerRoleKey(role))
        if (held === undefined || hidden.has(held.session)) {
          throw new EnvoyApiError({
            method: "GET",
            url: `http://envoy.test/v1/roles/${role}`,
            status: 404,
            responseBody: JSON.stringify({ error: "role not found" }),
          })
        }
        const { session: holder, instance } = held
        return {
          role,
          holder,
          ...(instance === "" ? {} : { client_instance_id: instance }),
          last_seen: 1,
          state: "live",
        }
      },
    }),
  }

  return {
    calls,
    named,
    client,
    passes,
    holders: (): Record<string, string> =>
      Object.fromEntries(Array.from(claims, ([role, { instance }]) => [role, instance])),
    registered: (): readonly string[] => [...registered.keys()],
    register: (session: string, instance: string): void => {
      registered.set(session, instance)
    },
    give: (role: string, claim: RoleClaim): void => {
      registerByClaim(claim.session)
      claims.set(listenerRoleKey(role), claim)
    },
    free: (role: string): void => {
      claims.delete(listenerRoleKey(role))
    },
    lapse: (instance: string): void => {
      lapsed.add(instance)
    },
    hide: (session: string): void => {
      hidden.add(session)
    },
    silence: (role: string, how: "unasked" | "answer lost" = "unasked"): void => {
      silent.set(role, how)
    },
    answerAgain: (): void => silent.clear(),
    failGiveBacks: (count: number): void => {
      failingGiveBacks = count
    },
    loseGiveBacks: (count: number): void => {
      lostGiveBacks = count
    },
    lateGiveBacksArrive: (): void => {
      for (const arrive of late.splice(0)) arrive()
    },
    cutAt(step: RoleStep, role: string): Promise<void> {
      const { promise, resolve: reached } = Promise.withResolvers<void>()
      next = { step, role, reached }
      return promise
    },
    resume(): void {
      for (const cut of cuts.splice(0)) cut.resolve()
    },
    endCuts(): void {
      for (const cut of cuts.splice(0)) cut.reject(new Error("the test ended"))
    },
    async heartbeats(): Promise<void> {
      const from = registrations
      await waitFor(async () => registrations >= from + 2, "two heartbeats")
    },
    async start(
      stateDirectory: string,
      clientInstanceID: string,
      extra: Parameters<typeof sessionOptions>[2] = {},
    ) {
      const notices: string[] = []
      const identity = new SessionIdentity(sessionID, "/tmp")
      const session = await startChannelSession(
        sessionOptions(identity, stateDirectory, {
          client,
          clientInstanceID,
          notifier: {
            notification: async ({ content }) => {
              notices.push(content)
            },
          },
          ...extra,
        }),
      )
      const runtime = { identity, client, session, clientInstanceID }
      const take = (role: string): Promise<unknown> =>
        executeEnvoyTool(runtime, "envoy_role_set", { role })
      return { session, notices, take }
    },
  }
}
