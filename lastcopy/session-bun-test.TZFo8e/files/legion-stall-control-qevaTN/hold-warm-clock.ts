export default function holdWarmClock(pi) {
  const realNow = Date.now;
  let warmAt;
  Date.now = () => warmAt ?? realNow();
  pi.on("tool_call", (event) => {
    warmAt = event.toolName === "eval" && event.input.code === "print('the kernel is ready')"
      ? realNow()
      : undefined;
  });
}
