export function dataAddress(blob: Blob, type: string): Promise<string> {
  const { promise, reject, resolve } = Promise.withResolvers<string>();
  const reader = new FileReader();
  reader.onload = () => {
    if (typeof reader.result === "string") resolve(reader.result);
    else reject(new Error("the picture's copy read as no address"));
  };
  reader.onerror = () => reject(reader.error);
  reader.readAsDataURL(new Blob([blob], { type }));
  return promise;
}
