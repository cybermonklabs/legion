export interface SilenceRead {
  readonly response: Response;
  readonly text: string;
}

export async function readUntilSilent(
  route: string,
  request: (signal: AbortSignal) => Promise<Response>,
  withinMs: number
): Promise<SilenceRead> {
  const silence = new AbortController();
  let timer = setTimeout(() => silence.abort(), withinMs);
  const arrived = () => {
    clearTimeout(timer);
    timer = setTimeout(() => silence.abort(), withinMs);
  };
  let response: Response;
  let text = "";
  try {
    response = await request(silence.signal);
    arrived();
    if (response.body !== null) {
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
        arrived();
        text += decoder.decode(chunk.value, { stream: true });
      }
      text += decoder.decode();
    }
  } catch (error) {
    if (!silence.signal.aborted) throw error;
    throw new Error(
      `the read of ${route} received nothing for ${withinMs / 1000} s (--read-within)`
    );
  } finally {
    clearTimeout(timer);
  }
  return { response, text };
}
