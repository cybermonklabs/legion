import { buildDispatchReference, type DispatchReferenceRoute } from "./routes";

export function referenceTriggerProps(route: DispatchReferenceRoute): {
  "data-dispatch-ref": string;
} {
  return { "data-dispatch-ref": buildDispatchReference(route) };
}
