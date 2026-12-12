import { expect, test } from "bun:test";
import { DISPATCH_EVENT_TYPES, isEventType } from "@legion/contracts/dispatch-api-constants";

import { EVENT_CLASS_RULES, EVENT_CLASSES, EVENT_TYPE_CLASSES } from "./event-classes";

/**
 * The event-class inventory of check `c-targeted-browser`. The contract lists every event type
 * once in `EVENT_TYPE_MEMBERS` (`@legion/contracts`'s `dispatch-api-event-members.ts`), which it
 * exports sorted as `DISPATCH_EVENT_TYPES` and tests a name against with `isEventType`. The browser
 * rows measure the classes of `event-classes.ts`, so a type that table gives no class is a type no
 * row measures, and this file fails naming it.
 */

test("every event type of the contract has an explicit class in the measured table", () => {
  const unclassed = DISPATCH_EVENT_TYPES.filter(
    (type) => !Object.hasOwn(EVENT_TYPE_CLASSES, type) || EVENT_TYPE_CLASSES[type].length === 0
  );
  expect(unclassed, "event types the measured class table gives no class").toEqual([]);
});

test("the measured class table names no type the contract does not hold", () => {
  expect(
    Object.keys(EVENT_TYPE_CLASSES).filter((type) => !isEventType(type)),
    "types in the measured class table that are no event type of the contract"
  ).toEqual([]);
});

test("every class the table gives a type is one a browser row measures, and every row's class holds a type", () => {
  const measured = new Set<string>(EVENT_CLASSES);
  const given = new Set(Object.values(EVENT_TYPE_CLASSES).flat());
  expect(
    [...given].filter((name) => !measured.has(name)),
    "classes no browser row measures"
  ).toEqual([]);
  expect(
    EVENT_CLASSES.filter((name) => !given.has(name)),
    "measured classes no event type belongs to"
  ).toEqual([]);
  expect(
    EVENT_CLASSES.filter((name) => !Object.hasOwn(EVENT_CLASS_RULES, name)),
    "measured classes with no rule"
  ).toEqual([]);
});
