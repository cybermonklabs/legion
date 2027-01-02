import type {
  ConsumerDeliveryHost,
  ConsumerDeliverySnapshot,
  ConsumerGapNotice,
} from "./consumer-delivery";
import type { WaitingGap } from "./host/records";
import type { RelayFrame } from "./relay-frame";
import type { DeliveryAnswer, EnvoyGapKey, ResumePoint } from "./transport";

const GAP_MESSAGES: Record<ConsumerGapNotice["kind"], string> = {
  retention_gap:
    "The notification stream no longer holds some messages published to this session while it was away: messages older than 72 hours may be missing. More messages can be lost in the same way until this session takes its next one or starts again after a stop.",
  stream_recreated:
    "Envoy's notification stream was recreated, so messages published to this session before that may be lost.",
};

function gapID(key: EnvoyGapKey): string {
  return `${key.stream_id}:${key.sequence}`;
}

function notice(stream: string | undefined, floor: number | undefined): WaitingGap {
  return {
    id: `retention-gap:${stream ?? ""}:${floor ?? crypto.randomUUID()}`,
    ...(stream === undefined ? {} : { stream }),
    ...(floor === undefined ? {} : { floor }),
  };
}

export function createGapNotices(
  host: ConsumerDeliveryHost,
  persist: (force?: boolean) => void,
  safely: (what: string, call: () => void) => void,
  log: (message: string, error?: unknown) => void
) {
  let closed = false;
  let gapTold = false;
  let replacedTold = false;
  let noticesStored: boolean | undefined;
  let gapFloor: number | undefined;
  let appliedGap: string | undefined;
  let pendingFloor: number | undefined;
  let waiting: WaitingGap | undefined;
  let gapGeneration = 0;
  let gapPending = false;
  let gapRestored = false;
  let gapDisplayQueued = false;
  const keyedGaps = new Set<string>();
  const displayedKeys = new Set<string>();
  const pendingKeys = new Map<string, number>();
  let pendingToken = 0;
  const confirmedGaps: EnvoyGapKey[] = [];
  let registeredGap: EnvoyGapKey | undefined;
  type GapAcceptance = "accepted" | "pending" | "rejected";
  const tellGap = (
    kind: ConsumerGapNotice["kind"],
    onAccepted?: () => void,
    onRejected?: () => void,
    key?: EnvoyGapKey,
    floor?: number,
    stream?: string
  ): GapAcceptance => {
    if (kind === "stream_recreated") replacedTold = true;
    try {
      const result = host.gap({
        kind,
        message: GAP_MESSAGES[kind],
        ...(key === undefined ? {} : { key }),
        ...(floor === undefined ? {} : { floor }),
        ...(stream === undefined ? {} : { stream }),
        ...(kind === "retention_gap" && key === undefined && waiting !== undefined
          ? { id: waiting.id }
          : {}),
      });
      if (result === "stored") {
        onAccepted?.();
        noticesStored = noticesStored !== false;
        return "accepted";
      }
      if (result instanceof Promise) {
        result.then(
          () => onAccepted?.(),
          (error) => {
            try {
              host.log("consumer delivery: async gap display failed", error);
            } catch {}
            onRejected?.();
          }
        );
        noticesStored = false;
        return "pending";
      }
      noticesStored = false;
      return "accepted";
    } catch (error) {
      try {
        host.log("consumer delivery: gap notice failed", error);
      } catch {}
      noticesStored = false;
      return "rejected";
    }
  };
  const retellPending = (streamID: string | undefined) => {
    const epoch = ++gapGeneration;
    waiting ??= notice(streamID, gapFloor);
    const retell = tellGap(
      "retention_gap",
      undefined,
      () => {
        if (gapGeneration !== epoch) return;
        gapRestored = true;
        gapDisplayQueued = false;
      },
      undefined,
      waiting.floor,
      waiting.stream
    );
    gapRestored = retell === "rejected";
    gapDisplayQueued = retell === "pending";
    gapPending = retell !== "accepted" || noticesStored === false;
  };
  const tellKeyedGap = async ({ stream_id, sequence }: EnvoyGapKey): Promise<void> => {
    const key: EnvoyGapKey = { stream_id, sequence };
    const id = gapID(key);
    if (keyedGaps.has(id)) return;
    keyedGaps.add(id);
    if (host.durableGap === undefined) {
      const token = ++pendingToken;
      const acceptance = tellGap(
        "retention_gap",
        () => {
          if (pendingKeys.get(id) !== token) return;
          pendingKeys.delete(id);
        },
        () => {
          if (pendingKeys.get(id) !== token) return;
          pendingKeys.delete(id);
          keyedGaps.delete(id);
          displayedKeys.delete(id);
        },
        key
      );
      if (acceptance === "pending") pendingKeys.set(id, token);
      else if (acceptance === "rejected") keyedGaps.delete(id);
      return;
    }
    try {
      await host.durableGap({ kind: "retention_gap", message: GAP_MESSAGES.retention_gap, key });
    } catch (error) {
      keyedGaps.delete(id);
      log(`the gap notice for sequence ${sequence} was not recorded; it stays unconfirmed`, error);
      return;
    }
    if (closed) return;
    confirmedGaps.push(key);
    safely("gap confirmation", () => persist(true));
  };
  return {
    startFrame() {
      noticesStored = undefined;
    },
    stored() {
      return noticesStored === true;
    },
    streamRecreated() {
      return tellGap("stream_recreated") === "pending";
    },
    switched(stream: string, initial: boolean) {
      appliedGap = undefined;
      gapFloor = undefined;
      pendingFloor = undefined;
      if (!initial && waiting?.stream !== stream) {
        waiting = undefined;
        gapPending = false;
        gapRestored = false;
        gapDisplayQueued = false;
        ++gapGeneration;
      }
      for (const keyId of pendingKeys.keys()) keyedGaps.delete(keyId);
      pendingKeys.clear();
    },
    beforeSwitch(frame: RelayFrame) {
      if (frame.gap && frame.gapKey === undefined && !gapTold) {
        const floor = frame.streamSeq - 1;
        waiting = notice(frame.streamID, floor);
        const epoch = ++gapGeneration;
        const result = tellGap(
          "retention_gap",
          undefined,
          () => {
            if (gapGeneration !== epoch) return;
            gapRestored = true;
            gapDisplayQueued = false;
          },
          undefined,
          floor,
          frame.streamID
        );
        gapPending = result !== "accepted" || noticesStored === false;
        gapRestored = result === "rejected";
        gapDisplayQueued = result === "pending";
      }
      return frame.gap && frame.gapKey === undefined && gapPending;
    },
    afterSwitch(frame: RelayFrame) {
      if (frame.gap && frame.gapKey !== undefined) {
        void tellKeyedGap(frame.gapKey);
      }
      gapTold = false;
    },
    registration() {
      replacedTold = false;
      registeredGap = confirmedGaps[0];
      return {
        ...(host.durableGap === undefined ? {} : { confirms_gap: true }),
        ...(registeredGap === undefined ? {} : { confirmed_gap: registeredGap }),
      };
    },
    answered(
      answer: DeliveryAnswer,
      streamID: string | undefined,
      asked: ResumePoint | undefined,
      floor: number,
      rewind: (floor: number) => void
    ) {
      if (
        registeredGap !== undefined &&
        (answer.gap_key === undefined || gapID(answer.gap_key) !== gapID(registeredGap))
      ) {
        confirmedGaps.shift();
        keyedGaps.delete(gapID(registeredGap));
      }
      registeredGap = undefined;
      noticesStored = undefined;
      const noticeID =
        answer.gap && answer.gap_key !== undefined && host.durableGap !== undefined && floor >= 0
          ? `${floor}:${gapID(answer.gap_key)}`
          : undefined;
      const alreadyApplied = noticeID !== undefined && noticeID === appliedGap;
      appliedGap = noticeID;
      if (answer.gap) {
        const sameStream = asked !== undefined && asked.stream_id === streamID;
        const settledFloor = gapFloor !== undefined ? gapFloor : -1;
        const inflight = pendingFloor !== undefined ? pendingFloor : -1;
        const highest = Math.max(settledFloor, inflight);
        const repeated = sameStream && highest >= 0 && floor >= 0 && floor <= highest;
        if (!alreadyApplied && sameStream && floor >= 0 && asked.seq > floor) {
          rewind(floor);
        }
        if (answer.gap_key !== undefined && host.durableGap !== undefined) {
          void tellKeyedGap(answer.gap_key);
        } else if (answer.gap_key !== undefined && keyedGaps.has(gapID(answer.gap_key))) {
        } else if (!replacedTold && (answer.gap_key !== undefined || !repeated)) {
          const keyId = answer.gap_key !== undefined ? gapID(answer.gap_key) : undefined;
          if (keyId !== undefined) keyedGaps.add(keyId);
          const canSetFloor = sameStream && floor >= 0;
          const epoch = ++gapGeneration;
          const token = keyId !== undefined ? ++pendingToken : 0;
          if (canSetFloor) pendingFloor = floor;
          gapRestored = false;
          if (keyId === undefined && (floor >= 0 || !gapPending || waiting === undefined)) {
            waiting = notice(streamID, floor >= 0 ? floor : undefined);
          }
          const acceptance = tellGap(
            "retention_gap",
            () => {
              if (keyId !== undefined) {
                if (pendingKeys.get(keyId) !== token) return;
                pendingKeys.delete(keyId);
              } else if (gapGeneration !== epoch) return;
              if (canSetFloor && pendingFloor === floor) {
                gapFloor = floor;
                pendingFloor = undefined;
              }
              persist();
            },
            () => {
              if (keyId !== undefined) {
                if (pendingKeys.get(keyId) !== token) return;
                pendingKeys.delete(keyId);
                keyedGaps.delete(keyId);
                displayedKeys.delete(keyId);
              } else if (gapGeneration !== epoch) return;
              pendingFloor = undefined;
              gapPending = true;
              gapRestored = true;
              gapDisplayQueued = false;
              persist();
            },
            answer.gap_key,
            floor >= 0 ? floor : undefined,
            streamID
          );
          if (acceptance === "accepted") {
            if (canSetFloor) {
              gapFloor = floor;
              pendingFloor = undefined;
            }
            gapPending = keyId === undefined && noticesStored === false;
            gapDisplayQueued = false;
          } else if (acceptance === "pending") {
            if (keyId !== undefined) pendingKeys.set(keyId, token);
            gapPending = true;
            gapDisplayQueued = true;
            persist();
          } else if (acceptance === "rejected") {
            if (keyId !== undefined) {
              keyedGaps.delete(keyId);
              displayedKeys.delete(keyId);
            }
            pendingFloor = undefined;
            gapPending = true;
            gapRestored = true;
            gapDisplayQueued = false;
          }
        } else if (!replacedTold && repeated && gapRestored) {
          retellPending(streamID);
        }
        gapTold = true;
      } else {
        pendingFloor = undefined;
        if (gapRestored && gapPending) {
          retellPending(streamID);
        } else if (!gapDisplayQueued) {
          gapFloor = undefined;
        }
      }
    },
    snapshot() {
      return {
        ...(gapFloor === undefined ? {} : { gap_floor: gapFloor }),
        ...(appliedGap === undefined ? {} : { gap_notice_id: appliedGap }),
        ...(gapPending ? { gap_pending: true } : {}),
        ...(gapPending && waiting !== undefined ? { waiting_gap: waiting } : {}),
        ...(displayedKeys.size === 0 ? {} : { gap_keys: Array.from(displayedKeys) }),
      };
    },
    restore(restored: ConsumerDeliverySnapshot) {
      gapFloor = restored.gap_floor;
      appliedGap = restored.gap_notice_id;
      waiting = restored.waiting_gap;
      gapPending = restored.gap_pending ?? false;
      gapRestored = gapPending;
      gapDisplayQueued = false;
      pendingFloor = undefined;
      keyedGaps.clear();
      displayedKeys.clear();
      pendingKeys.clear();
      for (const id of restored.gap_keys ?? []) {
        displayedKeys.add(id);
        keyedGaps.add(id);
      }
      ++gapGeneration;
    },
    gapDisplayed() {
      if (host.durableGap === undefined) {
        for (const id of keyedGaps) {
          if (!pendingKeys.has(id)) displayedKeys.add(id);
        }
      }
      if (gapPending) {
        gapPending = false;
        gapDisplayQueued = false;
      }
      persist();
    },
    close() {
      closed = true;
      ++gapGeneration;
      gapPending = false;
      gapRestored = false;
      gapDisplayQueued = false;
      pendingFloor = undefined;
      pendingKeys.clear();
      confirmedGaps.length = 0;
    },
  };
}
