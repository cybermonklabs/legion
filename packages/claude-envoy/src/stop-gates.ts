export function gatedStderr(stopping: () => boolean): (line: string) => void {
  return (line) => {
    if (!stopping()) process.stderr.write(line)
  }
}
