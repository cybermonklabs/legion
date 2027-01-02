import type { DeliveryCapability } from "@legion/contracts";

export const DELIVERY_COMMANDS = { aside: "/aside", btw: "/btw" } as const satisfies Record<
  Exclude<DeliveryCapability, "steer">,
  string
>;

export const ADDRESS_WORDS = {
  direct: "as a direct message",
  document: "another document",
  prepositions: ["for", "to"],
  reply: "as a reply",
} as const;

export const MOVED_SEND_WORDS = {
  anew: "Sending from here is a new write. Your text may appear twice.",
  made: (made: string) => `${made} there`,
  what: (noun: string) => `this ${noun}, sent `,
} as const;
