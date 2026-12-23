export function parseFrameJSON(text: string): unknown {
  const value: unknown = JSON.parse(text);
  if (typeof value === "string") return value.replace(LONE_SURROGATE, "\uFFFD");
  const containers: object[] = typeof value === "object" && value !== null ? [value] : [];
  for (let next = containers.pop(); next !== undefined; next = containers.pop()) {
    const members = next as Record<string, unknown>;
    Reflect.deleteProperty(members, "__proto__");
    let names = Object.keys(members);
    if (names.some((name) => name.search(LONE_SURROGATE) !== -1)) {
      const held = names.map((name) => members[name]);
      for (const name of names) delete members[name];
      names.forEach((name, index) => {
        members[name.replace(LONE_SURROGATE, "\uFFFD")] = held[index];
      });
      names = Object.keys(members);
    }
    for (const name of names) {
      const member = members[name];
      if (typeof member === "string") {
        const readable = member.replace(LONE_SURROGATE, "\uFFFD");
        if (readable !== member) members[name] = readable;
      } else if (typeof member === "object" && member !== null) {
        containers.push(member);
      }
    }
  }
  return value;
}

export const LONE_SURROGATE = /\p{Cs}/gu;
