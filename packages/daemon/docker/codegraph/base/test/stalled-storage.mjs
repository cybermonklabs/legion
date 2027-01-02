// A stand-in for Cloud Storage that takes each request and never answers it. requests lists "<method> <path>" of each
// request in order; closed(i, ms) says when request i's socket closed (Date.now()), or "open" when request i has not
// arrived and closed within ms. close() ends every connection the client left open, then the server.
import http from "node:http";

export async function stalledStorage() {
  const requests = [];
  const closes = [];
  const closing = (i) => {
    if (!closes[i]) {
      let resolve;
      const promise = new Promise((r) => {
        resolve = r;
      });
      closes[i] = { promise, resolve };
    }
    return closes[i];
  };
  const server = http.createServer((req) => {
    const i = requests.push(`${req.method} ${req.url}`) - 1;
    req.socket.once("close", () => closing(i).resolve(Date.now()));
    req.resume();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    endpoint: `http://127.0.0.1:${server.address().port}`,
    requests,
    closed: (i, ms) => {
      let timer;
      return Promise.race([
        closing(i).promise,
        new Promise((resolve) => {
          timer = setTimeout(resolve, ms, "open");
        }),
      ]).finally(() => clearTimeout(timer));
    },
    close: () => {
      server.closeAllConnections();
      return new Promise((resolve) => server.close(resolve));
    },
  };
}
