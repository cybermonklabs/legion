import { isAbsolute, relative, sep } from "node:path"

export function inside(path: string, root: string): boolean {
  const fromRoot = relative(root, path)
  return fromRoot !== ".." && !fromRoot.startsWith(`..${sep}`) && !isAbsolute(fromRoot)
}
