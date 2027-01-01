import type {
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveRevChanges,
  DeliveryLiveRevs,
} from "../../../api/types";

export function applyDelta<B extends DeliveryLiveBody>(body: B, delta: DeliveryLiveDelta): B {
  return { ...body, ...delta.set };
}

export function applyRevs(
  revs: DeliveryLiveRevs,
  changes: DeliveryLiveRevChanges
): DeliveryLiveRevs {
  return { ...revs, fields: { ...revs.fields, ...changes.fields } };
}
