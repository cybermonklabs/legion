export const pathStart = String.raw`(?:(?<![\w./\\-])|(?<=[a-z][a-z\d+.-]*:\/\/[^\s/'"]*)|(?<=\$\w+)|(?<=\$\{\w+\}))`;
const pathBody = String.raw`\/(?:api|healthz)(?:\/[\w.-]*[\w-])*`;
const pathEnd = String.raw`(?![\w/\\-])(?!\.[\w/\\-])`;
const routePath = new RegExp(`${pathStart}${pathBody}${pathEnd}`, "g");

export const routePaths = (text: string): string[] =>
  Array.from(text.matchAll(routePath), ([path]) => path);
