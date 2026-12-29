import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import type { HostAbiClient, HostAbiDisposition, HostAbiEvent } from "@legion/host-abi";
import {
  acceptUserTurn,
  type RetainedUserTurnRequest,
  type UserTurnAcceptance,
  type UserTurnRefusal,
} from "@legion/pi-shared/accept-user-turn";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import {
  HOST_ABI_METHODS,
  type PersonTurnAccepted,
  type PersonTurnEvent,
  renderFromEvent,
} from "@legion/pi-shared/person-turn-event";

export class RecipientChangedError extends Error {
  constructor(reason: string) {
    super(`recipient changed: ${reason}`);
    this.name = "RecipientChangedError";
  }
}

export interface SubscriberState {
  generation: number | null;
  conversation: string | undefined;
  acceptedCount: number;
  lastAccepted: PersonTurnAccepted | undefined;
  lastRefused: { messageId: string; reason: string; at: number } | undefined;
}

export interface SubscriberDeps {
  readonly session: string;
  readonly hostAbi: HostAbiClient;
  readonly dispatch: (timeoutMs: number) => Promise<DispatchClient | undefined>;
  readonly retained?: UserTurnAcceptance | undefined;
  readonly state: SubscriberState;
  readonly stderr?: (line: string) => void;
}

export function createSubscriberHandler(
  deps: SubscriberDeps
): (event: HostAbiEvent) => Promise<HostAbiDisposition> {
  const { session, hostAbi, dispatch, retained, state } = deps;
  const stderr = deps.stderr ?? ((line: string) => process.stderr.write(line));

  const handledKeys = new Set<string>();

  async function prefetchHandled(key: string): Promise<void> {
    try {
      const result = (await hostAbi.call(HOST_ABI_METHODS.turnState, session, {
        action: "handled",
        key,
      })) as { handled?: boolean } | undefined;
      if (result?.handled === true) {
        handledKeys.add(key);
      }
    } catch {}
  }

  function handled(key: string): boolean {
    return handledKeys.has(key);
  }

  async function handle(key: string, _delivery?: DispatchDelivery): Promise<void> {
    try {
      await hostAbi.call(HOST_ABI_METHODS.turnState, session, {
        action: "handle",
        key,
      });
      handledKeys.add(key);
    } catch {}
  }

  return async function handlePersonTurn(event: HostAbiEvent): Promise<HostAbiDisposition> {
    const data = event.data;
    if (data.type !== "person-turn") {
      return {
        id: event.id,
        accepted: false,
        result: { kind: "refused", messageId: event.id, reason: "not a person-turn" },
      };
    }
    if (data.session !== session) {
      return {
        id: event.id,
        accepted: false,
        result: { kind: "refused", messageId: event.id, reason: "wrong session" },
      };
    }
    if (data.delivery === undefined) {
      return {
        id: event.id,
        accepted: false,
        result: { kind: "refused", messageId: event.id, reason: "missing delivery" },
      };
    }

    const personEvent = data as unknown as PersonTurnEvent;

    if (personEvent.envelopeSource === undefined) {
      return {
        id: event.id,
        accepted: false,
        result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: "missing envelope source",
        },
      };
    }
    if (personEvent.actor === undefined) {
      return {
        id: event.id,
        accepted: false,
        result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: "missing actor",
        },
      };
    }

    if (typeof personEvent.generation !== "number") {
      return {
        id: event.id,
        accepted: false,
        result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: "missing generation",
        },
      };
    }

    const eventGeneration = personEvent.generation;
    const eventConversation = personEvent.conversation;

    if (state.generation === null) {
      return {
        id: event.id,
        accepted: false,
        result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: "session not registered (generation is null)",
        },
      };
    }

    if (eventGeneration !== state.generation) {
      return {
        id: event.id,
        accepted: false,
        result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: `stale generation: event ${eventGeneration} != live ${state.generation}`,
        },
      };
    }

    function checkRecipient(): void {
      if (state.generation === null) {
        throw new RecipientChangedError("session unregistered during acceptance");
      }
      if (eventGeneration !== state.generation) {
        throw new RecipientChangedError(
          `generation ${eventGeneration} != live ${state.generation}`
        );
      }
      if (
        state.conversation !== undefined &&
        eventConversation !== undefined &&
        eventConversation !== state.conversation
      ) {
        throw new RecipientChangedError(
          `conversation changed: event ${eventConversation} != live ${state.conversation}`
        );
      }
    }

    const rendered = renderFromEvent(personEvent) as RenderInboundResult;

    const frame =
      personEvent.storedAt !== undefined
        ? {
            storedAt: personEvent.storedAt,
            receivedAtMonotonicMs: performance.now(),
            claimFirstHandling:
              personEvent.firstHandling !== undefined
                ? () => ({
                    key: personEvent.firstHandling?.key,
                    token: personEvent.firstHandling?.token,
                  })
                : undefined,
          }
        : undefined;

    const attemptKey = handledAttemptKey(personEvent.delivery.id, personEvent.delivery.attempt);
    await prefetchHandled(attemptKey);

    try {
      checkRecipient();
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return {
          id: event.id,
          accepted: false,
          result: {
            kind: "refused",
            messageId: personEvent.delivery.id,
            reason: error.message,
          },
        };
      }
      throw error;
    }

    let result: Awaited<ReturnType<typeof acceptUserTurn>>;
    try {
      result = await acceptUserTurn({
        rendered,
        frame,
        handled,
        handle,
        dispatch,
        actorId: session,
        checkRecipient,
        retained,
        warn: (refusal: UserTurnRefusal) => {
          const { delivery, reason } = refusal;
          stderr(
            `dispatch: person-turn refused for ${delivery.id}#${delivery.attempt}: ${reason}\n`
          );
          state.lastRefused = {
            messageId: delivery.id,
            reason,
            at: Date.now(),
          };
        },
      });
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return {
          id: event.id,
          accepted: false,
          result: {
            kind: "refused",
            messageId: personEvent.delivery.id,
            reason: error.message,
          },
        };
      }
      throw error;
    }

    try {
      checkRecipient();
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return {
          id: event.id,
          accepted: false,
          result: {
            kind: "refused",
            messageId: personEvent.delivery.id,
            reason: error.message,
          },
        };
      }
      throw error;
    }

    if (result === "withdrawn") {
      return {
        id: event.id,
        accepted: false,
        result: { kind: "withdrawn", messageId: personEvent.delivery.id },
      };
    }

    if (result === undefined) {
      return {
        id: event.id,
        accepted: false,
        result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason:
            state.lastRefused?.messageId === personEvent.delivery.id
              ? state.lastRefused.reason
              : "not accepted",
        },
      };
    }

    state.acceptedCount++;
    const accepted: PersonTurnAccepted = {
      kind: "accepted",
      messageId: result.turn.messageId,
      body: result.turn.body,
      mode: result.turn.mode,
      conversation: eventConversation ?? state.conversation ?? session,
    };
    state.lastAccepted = accepted;
    return { id: event.id, accepted: true, result: accepted };
  };
}

export function fileBackedRetained(stateDir: string): UserTurnAcceptance {
  const retainedDir = join(stateDir, "retained-acceptance");

  function filePath(delivery: DispatchDelivery): string {
    return join(retainedDir, `${delivery.id}_${delivery.attempt}.json`);
  }

  return {
    async request(
      delivery: DispatchDelivery,
      create?: () => RetainedUserTurnRequest
    ): Promise<RetainedUserTurnRequest | undefined> {
      const path = filePath(delivery);
      try {
        const data = await readFile(path, "utf8");
        const parsed = JSON.parse(data) as RetainedUserTurnRequest;
        if (typeof parsed.key === "string") return parsed;
      } catch {}
      if (create === undefined) return undefined;
      const request = create();
      try {
        await mkdir(retainedDir, { recursive: true });
        await writeFile(path, JSON.stringify(request), "utf8");
      } catch {}
      return request;
    },
    async forget(delivery: DispatchDelivery): Promise<void> {
      const path = filePath(delivery);
      try {
        const { unlink } = await import("node:fs/promises");
        await unlink(path);
      } catch {}
    },
  };
}
