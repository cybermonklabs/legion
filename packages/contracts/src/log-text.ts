export const URL_NOT_PRINTED =
  "(not printed: it carries a credential or is not a plain http(s) URL)";

export function isCleanUrl(raw: string): boolean {
  for (let at = 0; at < raw.length; at += 1) {
    const code = raw.charCodeAt(at);
    if (code <= 0x20 || code >= 0x7f || `@%?#\\`.includes(raw[at] ?? "")) return false;
  }
  const scheme = /^(https?):\/\//i.exec(raw);
  if (scheme === null || !URL.canParse(raw)) return false;
  const rest = raw.slice(scheme[0].length);
  const slash = rest.indexOf("/");
  const hostPort = slash < 0 ? rest : rest.slice(0, slash);
  const path = slash < 0 ? "" : rest.slice(slash);
  return isHostPort(hostPort) && /^[A-Za-z0-9._~/-]*$/.test(path);
}

function isHostPort(hostPort: string): boolean {
  let host = hostPort;
  let port: string | undefined;
  if (hostPort.startsWith("[")) {
    const end = hostPort.indexOf("]");
    if (end < 0) return false;
    host = hostPort.slice(1, end);
    const after = hostPort.slice(end + 1);
    if (after !== "") {
      if (!after.startsWith(":")) return false;
      port = after.slice(1);
    }
    if (!/^[0-9A-Fa-f:.]+$/.test(host) || !URL.canParse(`http://[${host}]`)) return false;
  } else {
    const colon = hostPort.indexOf(":");
    if (colon >= 0) {
      host = hostPort.slice(0, colon);
      port = hostPort.slice(colon + 1);
    }
    if (!isDnsName(host)) return false;
  }
  return port === undefined || /^[0-9]{1,5}$/.test(port);
}

function isDnsName(name: string): boolean {
  if (name === "" || name.length > 253) return false;
  return name
    .split(".")
    .every((label) => /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/.test(label));
}

export function urlForText(url: string, setting: string): string {
  return isCleanUrl(url) ? url : `${setting} ${URL_NOT_PRINTED}`;
}

export function requestForText(base: string, requestUrl: string, setting: string): string {
  if (!isCleanUrl(base)) return `${setting} ${URL_NOT_PRINTED}`;
  const head = requestUrl.slice(0, base.length);
  const rest = requestUrl.slice(base.length);
  const follows = rest === "" || base.endsWith("/") || rest.startsWith("/") || rest.startsWith("?");
  if (head.toLowerCase() !== base.toLowerCase() || !follows) return `${setting} ${URL_NOT_PRINTED}`;
  return `${base}${rest}`;
}

export function isHttpUrl(value: string): boolean {
  if (!URL.canParse(value)) return false;
  const { protocol } = new URL(value);
  return protocol === "http:" || protocol === "https:";
}

const ERROR_CODE = /^[A-Za-z][A-Za-z0-9_]{0,63}$/;
const SYSCALL = /^[a-z]+$/;
const ERROR_NAME = /^[A-Za-z]+$/;

export function errorClass(error: unknown): string {
  if (!(error instanceof Error)) return `a thrown ${typeof error} (message withheld)`;
  const { code, syscall } = error as { code?: unknown; syscall?: unknown };
  if (typeof code === "string" && ERROR_CODE.test(code))
    return typeof syscall === "string" && SYSCALL.test(syscall) ? `${syscall} ${code}` : code;
  return `${ERROR_NAME.test(error.name) ? error.name : "Error"} (message withheld)`;
}
