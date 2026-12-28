export async function exitProcess(code: number): Promise<never> {
  await Promise.all([ended(process.stdout), ended(process.stderr)])
  process.exit(code)
}

function ended(stream: NodeJS.WriteStream): Promise<void> {
  return new Promise((settle) => {
    if (stream.destroyed || stream.writableFinished) return settle()
    stream.once("error", () => settle())
    stream.end(() => settle())
  })
}
