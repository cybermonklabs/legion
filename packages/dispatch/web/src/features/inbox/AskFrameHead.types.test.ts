import type { AskHeaderProps } from "../ask-body/AskHeader";

type AssertFalse<T extends false> = T;

// The old header lets a host add an arbitrary badge and a new line.
export type HeaderRejectsFreeBadge = AssertFalse<"badge" extends keyof AskHeaderProps ? true : false>;
