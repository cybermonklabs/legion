const PREFIX = "subagent~";
const CHILD_ID = /^[a-zA-Z0-9_-]{1,128}$/;
const MAX_PARENT_BYTES = 255;
const MAX_ENCODED_PARENT = Math.ceil((MAX_PARENT_BYTES * 4) / 3);

export function taskSubagentAddress(parent: string, child: string): string | undefined {
  if (
    !parent ||
    isTaskSubagentAddress(parent) ||
    Buffer.byteLength(parent) > MAX_PARENT_BYTES ||
    !CHILD_ID.test(child)
  ) {
    return undefined;
  }
  return `${PREFIX}${Buffer.from(parent).toString("base64url")}~${child}`;
}

export function isTaskSubagentAddress(address: string): boolean {
  return address.startsWith(PREFIX);
}

export function taskSubagentOwner(address: string): string | undefined {
  if (!isTaskSubagentAddress(address)) return undefined;
  const split = address.indexOf("~", PREFIX.length);
  if (split <= PREFIX.length || split > PREFIX.length + MAX_ENCODED_PARENT) return undefined;
  const encoded = address.slice(PREFIX.length, split);
  const parent = Buffer.from(encoded, "base64url").toString();
  return taskSubagentAddress(parent, address.slice(split + 1)) === address ? parent : undefined;
}
