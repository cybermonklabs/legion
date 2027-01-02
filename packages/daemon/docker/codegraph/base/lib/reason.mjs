// What a log line, a receipt or a state file says about an error. The log rule allows repository, commit, generation,
// engine, Job name, bucket, counts, HTTP status and exit codes, and an error's message can hold an absolute path (a
// file, a lock, a module). So the reason is the error's code (ENOENT, lock-timeout, an HTTP status), else its name
// (TypeError), else "error": never its message.
const TOKEN = /^[A-Za-z0-9_.-]{1,64}$/;

export function errorReason(error) {
  const code = error?.code;
  if (Number.isInteger(code) || (typeof code === "string" && TOKEN.test(code))) return String(code);
  const name = error?.name;
  if (typeof name === "string" && TOKEN.test(name)) return name;
  return "error";
}
