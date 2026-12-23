import type { ReactElement, ReactNode } from "react";
import type { AskHeaderProps } from "../ask-body/AskHeader";
import type { AskCardHead } from "./AskFrameHead";

type AssertFalse<T extends false> = T;
type AssertTrue<T extends true> = T;
type Places =
  | "issue"
  | "priority"
  | "urgency"
  | "status"
  | "who"
  | "time"
  | "kindMark"
  | "statusLine"
  | "actions"
  | "hostTrail"
  | "replied";

export type HeaderRejectsFreeBadge = AssertFalse<
  "badge" extends keyof AskHeaderProps ? true : false
>;
export type HeadHasNamedPlaces = AssertTrue<Places extends keyof AskCardHead ? true : false>;
export type HeadRejectsFreeLead = AssertFalse<"lead" extends keyof AskCardHead ? true : false>;
export type HeadRejectsHostLead = AssertFalse<"hostLead" extends keyof AskCardHead ? true : false>;
export type HeadRejectsFreeTrail = AssertFalse<"trail" extends keyof AskCardHead ? true : false>;
export type HeadRejectsFreeActs = AssertFalse<"acts" extends keyof AskCardHead ? true : false>;
type PlaceValue = NonNullable<AskCardHead[Places]>;
export type PlacesRejectReactNode = AssertFalse<
  NonNullable<ReactNode> extends PlaceValue ? true : false
>;
export type PlacesRejectElement = AssertFalse<ReactElement extends PlaceValue ? true : false>;
export type PlacesRejectRenderer = AssertFalse<(() => ReactNode) extends PlaceValue ? true : false>;
