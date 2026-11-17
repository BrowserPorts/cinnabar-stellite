// The page's side of the built-in core.
//
// Upstream's browser client reaches a relay over WebTransport or two WebSockets. Here there is
// no relay: the Go core runs in a worker of this page and reaches servers itself, over Wisp.
// The client's transport (web/transport/src/adapters.mjs) asks `globalThis.cinnabarCore` for
// its channels, and each one it is given here looks to it like the fallback's WebSocket, so
// the client's framing, account handling and reconnects are upstream's, unchanged.

const OPEN = 1;
const CLOSED = 3;

/** One channel of the relay protocol, carried to the core's worker instead of across a network. */
class CoreSocket {
  binaryType = "arraybuffer";
  bufferedAmount = 0;
  readyState = 0;
  onopen = null;
  onmessage = null;
  onclose = null;
  onerror = null;

  constructor(core, id, channel, protocol) {
    this.core = core;
    this.id = id;
    this.protocol = protocol;
    core.started.then(
      () => {
        if (this.readyState === CLOSED) return;
        core.worker.postMessage({ type: "open", id, channel });
        this.readyState = OPEN;
        this.onopen?.();
      },
      () => {
        if (this.readyState === CLOSED) return;
        this.onerror?.();
        this.ended();
      },
    );
  }

  send(bytes) {
    if (this.readyState !== OPEN) throw new Error("core channel closed");
    // The caller keeps its buffer, so the worker is sent a copy it can own
    const copy = bytes.slice();
    this.core.worker.postMessage({ type: "send", id: this.id, bytes: copy.buffer }, [copy.buffer]);
  }

  /** Called by the transport as it consumes a delivery, which lets the core send another */
  taken() {
    if (this.readyState === OPEN) this.core.worker.postMessage({ type: "taken", id: this.id });
  }

  close() {
    if (this.readyState === CLOSED) return;
    if (this.readyState === OPEN) this.core.worker.postMessage({ type: "close", id: this.id });
    this.ended();
  }

  /** The channel is over, whichever side ended it */
  ended() {
    if (this.readyState === CLOSED) return;
    this.readyState = CLOSED;
    this.core.sockets.delete(this.id);
    queueMicrotask(() => this.onclose?.());
  }
}

/**
 * Starts the core's worker against a Wisp endpoint and installs it as the client's transport.
 * The promise settles when the core is ready, or rejects with why it could not start. `lost` is
 * called if the core stops afterwards, which ends every channel. `refused` is called when the
 * Wisp server itself would not open a game connection, with "no-udp" or "blocked".
 */
export function startCore({ wisp, lost, refused }) {
  const worker = new Worker(new URL("./core-worker.js", import.meta.url));
  const core = { worker, sockets: new Map(), next: 1, started: null };
  let ready = false;
  core.started = new Promise((resolve, reject) => {
    const stop = (message) => {
      for (const socket of [...core.sockets.values()]) socket.ended();
      if (ready) lost?.(message);
      else reject(new Error(message));
    };
    worker.onmessage = ({ data }) => {
      if (data.type === "ready") {
        ready = true;
        resolve();
      } else if (data.type === "data") {
        core.sockets.get(data.id)?.onmessage?.({ data: data.bytes });
      } else if (data.type === "ended") {
        core.sockets.get(data.id)?.ended();
      } else if (data.type === "refused") {
        refused?.(data.reason);
      } else if (data.type === "failed") {
        stop(data.message);
      }
    };
    worker.onerror = (event) => stop(event.message || "The network core could not be loaded");
  });
  globalThis.cinnabarCore = {
    socket(channel, protocol) {
      const id = core.next++;
      const socket = new CoreSocket(core, id, channel, protocol);
      core.sockets.set(id, socket);
      return socket;
    },
  };
  // `?trace` logs every Wisp stream's packets, for following a connection that will not come up
  const trace = new URLSearchParams(location.search).has("trace");
  worker.postMessage({ type: "start", wisp, userAgent: navigator.userAgent, trace });
  return core.started;
}
