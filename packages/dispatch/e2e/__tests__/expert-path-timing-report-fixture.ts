import { matchDeliveryRequests } from "../../scripts/expert-path/expert-path-delivery";
import { admittedRequests, makeAdmittedReport } from "../../scripts/expert-path/expert-path-report";
import {
  type Inputs,
  type RequestDelivery,
  type Summary,
  selectionAssets,
} from "../../scripts/expert-path/expert-path-schema";

export function makeReport(input: Inputs, requestDeliveries?: readonly RequestDelivery[]): Summary {
  const { selection } = input;
  const scoped: Inputs =
    selection === undefined ? input : { ...input, ...admittedRequests(input, selection) };
  const assets = selection === undefined ? undefined : selectionAssets(selection);
  const pairs =
    requestDeliveries ??
    matchDeliveryRequests(scoped.requests, scoped.requestWindow ?? scoped.window, assets);
  return makeAdmittedReport(scoped, pairs);
}
