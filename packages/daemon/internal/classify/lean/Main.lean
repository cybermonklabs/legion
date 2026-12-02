import Classify.Link

/-! `classify-model`: the copy of the fold behind a pipe. One line of the call protocol
(`LeanWire.serve`) per stdin line, its answer on one stdout line, through
`Classify.Link.serveLine`, the same function the `leanlink` build of the Go tests calls through
cgo. The untagged comparison tests start it when `CLASSIFY_MODEL` names it. -/

partial def loop (stdin : IO.FS.Stream) (stdout : IO.FS.Stream) : IO Unit := do
  let line ← stdin.getLine
  if line.isEmpty then return
  stdout.putStrLn (Classify.Link.serveLine line)
  stdout.flush
  loop stdin stdout

def main : IO Unit := do
  loop (← IO.getStdin) (← IO.getStdout)
