export const MAX_ANSWER_BYTES = 1 << 20;

export async function answerText(answer: Response): Promise<string> {
  const reader = answer.body?.getReader();
  if (reader === undefined) return "";
  const chunks: Uint8Array[] = [];
  let read = 0;
  while (read < MAX_ANSWER_BYTES) {
    const { done, value } = await reader.read();
    if (done) break;
    const kept = value.subarray(0, MAX_ANSWER_BYTES - read);
    chunks.push(kept);
    read += kept.length;
  }
  await reader.cancel().catch(() => undefined);
  return Buffer.concat(chunks).toString("utf8");
}
