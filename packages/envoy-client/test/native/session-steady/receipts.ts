import {
  SESSION_REFUSE_STATUSES,
  type SessionPlace,
  type SessionPlaces,
  type SessionReceiptRequest,
  type SessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import { session, zero } from "../session-bench";
import { type Answer, type Answers, elsewhere, OTHER_STORE, otherOf, REFUSALS } from "./service";

type Receipt = Omit<SessionReceiptRequest, "request_id">;
type Refusal = Omit<SessionRefuseRequest, "request_id">;

const placeAt = ({ log_id }: Receipt, seq: bigint): SessionPlace => ({
  seq,
  log_seq: seq * 10n,
  log_id,
});

const placesOf = (
  { mailbox_id, log_id, places }: Receipt,
  change: Partial<SessionPlaces> = {}
): { readonly result: SessionPlaces } => ({ result: { mailbox_id, log_id, places, ...change } });

const at = (receipt: Receipt, place: SessionPlace) =>
  placesOf(receipt, { places: new Map([[session, place]]) });

/** @internal What the service can answer to a receipt, the right answer first. */
export const RECEIPTS: Answers<Receipt, SessionPlaces> = {
  right: (receipt, service) => {
    service.place = receipt.places.get(session)?.seq ?? service.place;
    return placesOf(receipt);
  },
  ...REFUSALS,
  ...elsewhere("receipt"),
  "no place": (receipt) => placesOf(receipt, { places: new Map() }),
  "the place 0": (receipt) => at(receipt, { ...zero, log_id: receipt.log_id }),
  "a place that is one lower": (receipt) => {
    const seq = receipt.places.get(session)?.seq ?? 0n;
    return at(receipt, placeAt(receipt, seq > 0n ? seq - 1n : 0n));
  },
  "a place that no page has shown": (receipt) => at(receipt, placeAt(receipt, 9n)),
  "the places of another mailbox": (receipt) => placesOf(receipt, { mailbox_id: OTHER_STORE }),
  "the places of the other one of two mailboxes": (receipt) =>
    placesOf(receipt, { mailbox_id: otherOf(receipt.mailbox_id) }),
  "the places of a new mailbox each time": (receipt, _service, turn) =>
    placesOf(receipt, { mailbox_id: `places-${turn}` }),
};

const statuses: Answers<Refusal, { readonly status: (typeof SESSION_REFUSE_STATUSES)[number] }> =
  Object.fromEntries(
    SESSION_REFUSE_STATUSES.map((status): [string, Answer<Refusal, { status: typeof status }>] => [
      status,
      () => ({ result: { status } }),
    ])
  );

/** @internal What the service can answer to a refusal of a copy, the right answer first. */
export const REFUSED_COPIES = {
  right: () => ({ result: { status: "refused" } }),
  ...statuses,
  ...REFUSALS,
  ...elsewhere("refusal"),
} satisfies Answers<Refusal, { readonly status: (typeof SESSION_REFUSE_STATUSES)[number] }>;
