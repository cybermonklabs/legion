import dashboardPages from "./dashboard-pages.json" with { type: "json" };

export const DISPATCH_DASHBOARD_PAGES: {
  readonly tabs: readonly { readonly page: string; readonly reference: string }[];
  readonly document_segments: readonly string[];
  readonly document_pages: Readonly<Record<string, readonly string[]>>;
  readonly references: readonly { readonly href: string; readonly ref: string }[];
} = dashboardPages;

export interface DispatchHrefItem {
  id: string;
  kind: "ask" | "comment";
}

export function hasControlCharacter(value: string): boolean {
  return /\p{Cc}/u.test(value);
}

export function itemFromSearch(search: string): DispatchHrefItem | undefined | null {
  const params = new URLSearchParams(search);
  const ask = params.get("ask");
  const comment = params.get("comment");
  if (ask === null && comment === null) {
    return undefined;
  }
  if (ask !== null && comment !== null) {
    return null;
  }
  const raw = ask ?? comment ?? "";
  if (raw === "" || raw.includes("/")) {
    return null;
  }
  let id: string;
  try {
    id = decodeURIComponent(raw);
  } catch {
    return null;
  }
  if (hasControlCharacter(id)) {
    return null;
  }
  return ask === null ? { id, kind: "comment" } : { id, kind: "ask" };
}

export const DISPATCH_HREF_REFERENCES: readonly { href: string; ref: string }[] = [
  ...DISPATCH_DASHBOARD_PAGES.references,
  { href: "/issues/CORE-1", ref: "dispatch://CORE-1" },
  { href: "/issues/CORE-1/spec", ref: "dispatch://CORE-1/spec" },
  { href: "/issues/CORE-1/decisions#b-ship-it", ref: "dispatch://CORE-1/decisions" },
  {
    href: "/issues/CORE-1/comments/11111111-1111-4111-8111-111111111111",
    ref: "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111",
  },
  {
    href: "/issues/CORE-1/asks/22222222-2222-4222-8222-222222222222",
    ref: "dispatch://CORE-1/ask/22222222-2222-4222-8222-222222222222",
  },
  {
    href: "/issues/CORE-1/messages/33333333-3333-4333-8333-333333333333",
    ref: "dispatch://CORE-1/message/33333333-3333-4333-8333-333333333333",
  },
  {
    href: "/issues/CORE-1/spec?comment=44444444-4444-4444-8444-444444444444",
    ref: "dispatch://CORE-1/comment/44444444-4444-4444-8444-444444444444",
  },
  {
    href: "/issues/CORE-1/artifacts/notes-md?comment=55555555-5555-4555-8555-555555555555",
    ref: "dispatch://CORE-1/comment/55555555-5555-4555-8555-555555555555",
  },
  {
    href: "/issues/CORE-1/spec?ask=66666666-6666-4666-8666-666666666666",
    ref: "dispatch://CORE-1/ask/66666666-6666-4666-8666-666666666666",
  },
  {
    href: "/issues/CORE-1/artifacts/notes-md?ask=77777777-7777-4777-8777-777777777777",
    ref: "dispatch://CORE-1/ask/77777777-7777-4777-8777-777777777777",
  },
  {
    href: "/projects/CORE/documents/handbook-md",
    ref: "dispatch://CORE/artifact/handbook-md",
  },
  {
    href: "/projects/CORE/documents/handbook-md?comment=88888888-8888-4888-8888-888888888888",
    ref: "dispatch://CORE/artifact/handbook-md/comment/88888888-8888-4888-8888-888888888888",
  },
  {
    href: "/projects/CORE/documents/handbook-md?ask=99999999-9999-4999-8999-999999999999",
    ref: "dispatch://CORE/artifact/handbook-md/ask/99999999-9999-4999-8999-999999999999",
  },
  { href: "/issues/CORE-1/spec#b-ship-it", ref: "dispatch://CORE-1/spec#b-ship-it" },
  {
    href: "/issues/CORE-1/artifacts/notes-md#b-ship-it",
    ref: "dispatch://CORE-1/artifact/notes-md#b-ship-it",
  },
  {
    href: "/projects/CORE/documents/handbook-md#b-ship-it",
    ref: "dispatch://CORE/artifact/handbook-md#b-ship-it",
  },
  {
    href: "/issues/CORE-1/comments/11111111-1111-4111-8111-111111111111#b-b2",
    ref: "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111#b-b2",
  },
  {
    href: "/issues/CORE-1/messages/33333333-3333-4333-8333-333333333333#b-b2",
    ref: "dispatch://CORE-1/message/33333333-3333-4333-8333-333333333333#b-b2",
  },
  {
    href: "/issues/CORE-1/asks/22222222-2222-4222-8222-222222222222#b-b3",
    ref: "dispatch://CORE-1/ask/22222222-2222-4222-8222-222222222222#b-b3",
  },
  {
    href: "/projects/CORE/documents/handbook-md?comment=88888888-8888-4888-8888-888888888888#b-b2",
    ref: "dispatch://CORE/artifact/handbook-md/comment/88888888-8888-4888-8888-888888888888",
  },
  {
    href: "/projects/CORE/documents/handbook-md?ask=99999999-9999-4999-8999-999999999999#b-b2",
    ref: "dispatch://CORE/artifact/handbook-md/ask/99999999-9999-4999-8999-999999999999",
  },
  {
    href: "/issues/CORE-1/spec#b-d%C3%A9cision%3A1",
    ref: "dispatch://CORE-1/spec#b-d%C3%A9cision%3A1",
  },
  { href: "/issues/CORE-1/spec#top", ref: "dispatch://CORE-1/spec" },
  { href: "/issues/CORE-1/spec?v=2#b-ship-it", ref: "dispatch://CORE-1/artifact/spec@v2" },
  {
    href: "/issues/CORE-1/artifacts/notes-md?v=2#b-ship-it",
    ref: "dispatch://CORE-1/artifact/notes-md@v2",
  },
  {
    href: "/projects/CORE/documents/handbook-md?version=3#b-ship-it",
    ref: "dispatch://CORE/artifact/handbook-md@v3",
  },
  {
    href: "/agents/session-0123456789abcdef/artifacts/cover-png?ask=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
    ref: "dispatch://agent/session-0123456789abcdef/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
  },
  {
    href: "/agents/s1%3B%C3%A9/artifacts/cover-png?ask=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
    ref: "dispatch://agent/s1;é/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
  },
  {
    href: "/agents/s1%3B%C3%A9/artifacts/cover-png?v=2&ask=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa#b-b3",
    ref: "dispatch://agent/s1;é/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
  },
  {
    href: "/agents/session-0123456789abcdef/artifacts/cover-png?comment=cccccccc-cccc-4ccc-8ccc-cccccccccccc",
    ref: "dispatch://agent/session-0123456789abcdef/comment/cccccccc-cccc-4ccc-8ccc-cccccccccccc",
  },
  {
    href: "/agents/s1%3B%C3%A9/artifacts/cover-png?comment=cccccccc-cccc-4ccc-8ccc-cccccccccccc#b-b2",
    ref: "dispatch://agent/s1;é/comment/cccccccc-cccc-4ccc-8ccc-cccccccccccc",
  },
];
