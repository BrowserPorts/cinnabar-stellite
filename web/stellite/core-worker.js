// The core's worker: Go's runtime and the core built for js/wasm (core/cmd/bedrock-web-core).
// It has its own thread so signing in, encrypting and unpacking a server's packets never hold
// one of the game's frames. core.mjs starts it and is its only peer.
importScripts("./wasm_exec.js");

let core = null;

/** Tells the page the core cannot run, with a reason a player can read. */
function failed(error) {
  self.postMessage({ type: "failed", message: error instanceof Error ? error.message : String(error) });
}

/** Starts the core against one Wisp endpoint and hands its streams' bytes back to the page. */
async function start(wisp, userAgent, trace) {
  // The object the core reads its settings from and installs its functions on
  self.cinnabarCore = {
    wisp,
    userAgent,
    trace,
    deliver(id, bytes) {
      self.postMessage({ type: "data", id, bytes: bytes.buffer }, [bytes.buffer]);
    },
    ended(id) {
      self.postMessage({ type: "ended", id });
    },
    refused(reason) {
      self.postMessage({ type: "refused", reason });
    },
    ready() {
      core = self.cinnabarCore;
      self.postMessage({ type: "ready" });
    },
  };
  const go = new Go();
  const { instance } = await WebAssembly.instantiateStreaming(fetch("./bedrock-core.wasm"), go.importObject);
  // Resolves only if the core exits, which it never does while the page lives
  await go.run(instance);
  throw new Error("The network core stopped");
}

self.onmessage = ({ data }) => {
  if (data.type === "start") {
    start(data.wisp, data.userAgent, data.trace).catch(failed);
    return;
  }
  if (!core) return;
  if (data.type === "open") core.open(data.id, data.channel);
  else if (data.type === "send") core.send(data.id, new Uint8Array(data.bytes));
  else if (data.type === "close") core.close(data.id);
  else if (data.type === "taken") core.taken(data.id);
};
