export const pathStart = String.raw`(?:(?<![\w./\\-])|(?<=[a-z][a-z\d+.-]*:\/\/[^\s/'"]*)|(?<=[\w.-]:\d+)|(?<=\$\w+)|(?<=\$\{\w+\})|(?<=%s))`;
const namespace = String.raw`\/(?:api|healthz)`;
const segment = String.raw`\/[\w.-]*[\w-]`;
const pathBody = `${namespace}(?:${segment})*`;
const pathEnd = String.raw`(?:(?![\w/\\-])(?!\.[\w/\\-])|(?<=${namespace}(?:${segment})+)(?=\/(?![\w./\\-])))`;
const routePath = new RegExp(`${pathStart}${pathBody}${pathEnd}`, "g");

export const routePaths = (text: string): string[] =>
  Array.from(text.matchAll(routePath), ([path]) => path);
