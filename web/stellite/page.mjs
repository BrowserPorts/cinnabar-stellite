// The Stellite page: the game on a full-window canvas, with the launcher drawn over it.
//
// Upstream's page (web/site/index.html) is a setup form for a client that reaches a relay. This
// one has no relay to connect: it starts the core in the page (core.mjs), which reaches servers
// over the Wisp endpoint the page was opened with, then loads the client and its assets from
// beside itself and offers sign-in and a server to join.
import init, {
  Page,
  Carriers,
  BrowserInput,
  SoundSource,
  sound_bank_filename,
  sound_bank_header_bytes,
  sound_bank_prefix_bytes,
  manifest_limit,
} from "./pkg/web_client.js";
import { boundedBytes, canvasEdges, pageLifecycle } from "./edges.mjs";
import { openSoundBank } from "./audio.mjs";
import { startCore } from "./core.mjs";

const element = (id) => document.getElementById(id);
const show = (id, visible) => (element(id).hidden = !visible);

/** Where the assets and the cache of them live, beside this page */
const ASSETS = new URL("./assets/", import.meta.url);
const CARRIER_CACHE = "cinnabar-carriers-v1";
const RECENT_KEY = "stellite.bedrock.servers";
const RECENT_MAX = 6;

/**
 * The Wisp endpoint every connection leaves through. Stellite names the player's own choice in
 * `?wisp=`; a page opened by hand uses the endpoint its own host serves.
 */
function wispEndpoint() {
  const named = new URLSearchParams(location.search).get("wisp");
  if (named) {
    try {
      const url = new URL(named);
      if (url.protocol === "ws:" || url.protocol === "wss:") return url.href;
    } catch {
      // Falls through to the page's own host
    }
  }
  return `${location.protocol === "http:" ? "ws:" : "wss:"}//${location.host}/wisp/`;
}

/** Ends startup with a reason, leaving only a way to try again */
function fatal(message) {
  show("loading", false);
  show("launcher", false);
  show("fatal", true);
  show("scrim", true);
  element("fatal-text").textContent = message;
}

function loading(label, fraction) {
  element("loading-label").textContent = label;
  const percent = Math.round(Math.min(1, Math.max(0, fraction)) * 100);
  element("loading-bar").firstElementChild.style.width = `${percent}%`;
  element("loading-bar").setAttribute("aria-valuenow", String(percent));
}

const megabytes = (bytes) => `${(bytes / 1048576).toFixed(bytes < 10485760 ? 1 : 0)} MB`;
const hex = (bytes) => Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");

/** Reads a response of a known size, reporting bytes as they arrive */
async function readExact(response, size, arrived) {
  if (!response.ok || !response.body) throw new Error("A game file could not be downloaded");
  const reader = response.body.getReader();
  const bytes = new Uint8Array(size);
  let used = 0;
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      if (value.length > size - used) throw new Error("A game file is larger than its index says");
      bytes.set(value, used);
      used += value.length;
      arrived(value.length);
    }
  } finally {
    await reader.cancel().catch(() => {});
  }
  if (used !== size) throw new Error("A game file arrived incomplete");
  return bytes;
}

/**
 * Downloads the startup carriers the client names, keeping each in Cache Storage under its
 * digest, so a second visit reads them from the device and a new build fetches only what changed.
 * Rust checks every carrier's length and digest as it is admitted, cached or not.
 */
async function downloadCarriers(carriers, manifest) {
  const wanted = JSON.parse(carriers.entries()).map(([name, path, required]) => ({
    name,
    path,
    required: required !== false,
    entry: manifest.entries.find((entry) => entry.name === name),
  }));
  const total = wanted.reduce((sum, item) => sum + (item.entry?.bytes ?? 0), 0);
  let done = 0;
  const arrived = (count) => {
    done += count;
    loading(`Downloading the game, ${megabytes(done)} of ${megabytes(total)}`, done / total);
  };
  const cache = await caches.open(CARRIER_CACHE).catch(() => null);
  const kept = new Set();
  for (const item of wanted) {
    let hit = null;
    let bytes = null;
    try {
      if (!item.entry) throw new Error("A game file is missing from the index");
      const url = new URL(item.path, ASSETS);
      const key = `${url.href}?sha256=${hex(item.entry.sha256)}`;
      kept.add(key);
      hit = await cache?.match(key).catch(() => undefined);
      if (hit) {
        bytes = await boundedBytes(hit, item.entry.bytes);
        hit = null;
        arrived(bytes.length);
      } else {
        bytes = await readExact(await fetch(url, { credentials: "omit" }), item.entry.bytes, arrived);
        // Write to Cache Storage before copying into Wasm so the cache IPC buffer is freed
        // before Wasm allocates its copy, reducing peak RAM from 3x to 2x carrier size
        await cache?.put(key, new Response(bytes, { headers: { "content-length": String(bytes.length) } })).catch(() => {});
      }
      // Admission is the check: any copy that fails it is dropped from Cache Storage
      try {
        carriers.insert(item.name, bytes);
      } catch (error) {
        await cache?.delete(key).catch(() => {});
        throw error;
      } finally {
        // Release the JS carrier buffer immediately after Wasm admission so GC can reclaim it
        // before the next carrier is fetched
        bytes = null;
      }
    } catch (error) {
      if (item.required) throw error;
    } finally {
      hit = null;
      bytes = null;
    }
  }
  // Carriers of an older build are no longer named by any index
  for (const request of (await cache?.keys().catch(() => [])) ?? []) {
    if (!kept.has(request.url)) await cache.delete(request).catch(() => {});
  }
}

/** Loads the assets and starts the client on the canvas */
async function startGame(input) {
  const response = await fetch(new URL("manifest.json", ASSETS), { credentials: "omit", cache: "no-cache" });
  if (!response.ok) throw new Error("The game's files are not on this server");
  const manifest = JSON.parse(new TextDecoder().decode(await boundedBytes(response, manifest_limit(), false)));
  let carriers = new Carriers(JSON.stringify(manifest));
  let sound;
  try {
    await downloadCarriers(carriers, manifest);
    loading("Starting the game", 1);
    try {
      const bank = await openSoundBank(new URL(sound_bank_filename(), ASSETS), sound_bank_header_bytes(), sound_bank_prefix_bytes);
      sound = new SoundSource(bank.prefix, bank.total, bank.source);
    } catch (error) {
      console.warn("Sound is unavailable", error);
    }
    const identity = crypto.getRandomValues(new BigInt64Array(1))[0] || 1n;
    const prepared = carriers;
    const audio = sound;
    carriers = undefined;
    sound = undefined;
    return prepared.boot("#game", input, identity, audio);
  } finally {
    carriers?.free();
    sound?.free();
  }
}

function recentServers() {
  try {
    const stored = JSON.parse(localStorage.getItem(RECENT_KEY) ?? "[]");
    return Array.isArray(stored) ? stored.filter((value) => typeof value === "string").slice(0, RECENT_MAX) : [];
  } catch {
    return [];
  }
}

function rememberServer(address) {
  const servers = [address, ...recentServers().filter((value) => value !== address)].slice(0, RECENT_MAX);
  try {
    localStorage.setItem(RECENT_KEY, JSON.stringify(servers));
  } catch {
    // The list is a convenience; a browser that refuses storage still plays
  }
}

function drawRecent() {
  const list = element("recent");
  list.replaceChildren(
    ...recentServers().map((address) => {
      const chip = document.createElement("button");
      chip.type = "button";
      chip.textContent = address;
      chip.onclick = () => {
        element("server").value = address;
        element("join-form").requestSubmit();
      };
      return chip;
    }),
  );
}

/** What each stage of a join reads as while the world is on its way */
function joinProgress(connect) {
  if (connect.stage === "packs") {
    if (connect.total_bytes) return `Downloading resource packs, ${megabytes(connect.received_bytes ?? 0)} of ${megabytes(connect.total_bytes)}`;
    return connect.packs_total ? `Loading resource packs, ${connect.packs_done ?? 0} of ${connect.packs_total}` : "Loading resource packs";
  }
  return connect.stage === "connecting" ? "Connecting to the server" : "";
}

async function main() {
  if (!("gpu" in navigator)) return fatal("This browser has no WebGPU\nPlay in a current Chrome, Edge or Safari");
  element("reload").onclick = () => location.reload();
  const canvas = element("game");
  let input = null;
  let page = null;
  let game = null;
  /** Whether a join is under way or a world is on screen */
  let session = false;
  /** Whether the player is on the touch controls, which need no pointer lock and bring their own menu button */
  let touching = false;

  const error = (message) => {
    element("error").textContent = message ?? "";
    show("error", Boolean(message));
  };
  const progress = (text) => {
    element("progress-text").textContent = text;
    show("progress", Boolean(text));
  };
  /** Why the Wisp server would not open the last game connection, when it was the one that refused */
  let refusal = "";
  const REFUSALS = {
    "no-udp": "This Wisp server does not carry UDP, which Bedrock servers need\nChoose another Wisp server in Stellite's settings",
    blocked: "This Wisp server does not allow that server's address or port\nChoose another Wisp server in Stellite's settings",
  };
  /** Shows the launcher again after a session ends, with why if it ended badly */
  const leave = (message) => {
    if (refusal) message = REFUSALS[refusal] ?? message;
    refusal = "";
    session = false;
    progress("");
    screen = false;
    show("paused", false);
    show("pause", false);
    show("link", false);
    show("scrim", true);
    if (document.pointerLockElement === canvas) document.exitPointerLock();
    error(message);
    drawRecent();
  };
  /** Whether the player asked to sign in and Microsoft has not answered with a code or an account yet */
  let signingIn = false;
  let known = null;
  /** Draws the account as the client last reported it */
  const account = (state = known) => {
    known = state;
    const signedIn = state?.state === "signed_in";
    const awaiting = state?.state === "awaiting_code" && Boolean(state.user_code);
    if (signedIn || awaiting) signingIn = false;
    show("signed-in", signedIn);
    show("awaiting", awaiting);
    show("starting-sign-in", signingIn);
    show("signed-out", !signedIn && !awaiting && !signingIn);
    element("gamertag").textContent = state?.gamertag || "your account";
    element("code").textContent = awaiting ? state.user_code : "";
    element("verification").removeAttribute("href");
    if (awaiting && state.verification_uri) {
      try {
        const url = new URL(state.verification_uri);
        if (url.protocol === "https:") element("verification").href = url.href;
      } catch {
        // A prompt without a usable link still shows its code
      }
    }
  };

  /** Everything the client reports: account changes, join stages and failures */
  const observe = (json) => {
    const event = JSON.parse(json);
    if (event.account) {
      if (event.account.state === "failed") {
        signingIn = false;
        error(event.account.reason || "Microsoft sign-in did not complete");
      }
      account(event.account);
    }
    if (event.connect && session) progress(joinProgress(event.connect));
    if (event.state === "joining") progress("Connecting to the server");
    if (event.state === "transferring") progress("Moving to another server");
    if (event.state === "disconnected" && session) leave();
    if (event.error) {
      signingIn = false;
      if (session) leave(event.error);
      else error(event.error);
      account();
    }
  };

  try {
    loading("Loading the game", 0);
    const core = startCore({
      wisp: wispEndpoint(),
      lost: (message) => fatal(`${message}\nReload to start again`),
      refused: (reason) => (refusal = reason),
    });
    // The client is what takes the time, so the core's failure waits to be reported after it
    core.catch(() => {});
    await init();
    // The client's own objects exist only once it has loaded
    input = new BrowserInput();
    game = await startGame(input);
    await core;
  } catch (failure) {
    return fatal(failure instanceof Error ? failure.message : String(failure));
  }

  page = new Page(location.origin, observe);
  const audio = {
    resume: () => game.resume_audio(),
    suspend: () => game.suspend_audio(),
  };
  /** Whether the inventory, chat or another screen is open over the world, as the game last said */
  let screen = false;
  /** Whether the mouse was captured when that screen opened, to capture it again when it closes */
  let recapture = false;
  const stop = canvasEdges(canvas, input, audio, window, document, () => !screen);
  pageLifecycle(input, audio, () => page, () => {
    stop();
    game.free();
    input.free();
    page.free();
  });
  document.addEventListener("pointerlockchange", () => {
    const locked = document.pointerLockElement === canvas;
    if (locked) touching = false;
    show("paused", session && !locked && !touching && !screen);
    // The first lock is the player arriving in the world, which is what the stages led to
    if (locked) progress("");
  });
  canvas.addEventListener("pointerdown", (event) => {
    if (event.pointerType !== "touch" || !session) return;
    touching = true;
    show("paused", false);
    progress("");
  });
  const keys = element("keys");
  /** Sends one key to the game as a keyboard would, for text the touch keyboard produced */
  const typeKey = (key, code = "") => {
    for (const type of ["keydown", "keyup"]) canvas.dispatchEvent(new KeyboardEvent(type, { key, code, bubbles: true, cancelable: true }));
  };
  keys.addEventListener("input", (event) => {
    if (event.inputType === "deleteContentBackward") typeKey("Backspace", "Backspace");
    else for (const character of event.data ?? "") typeKey(character);
    // Kept non-empty so a backspace always has something to delete and so reaches here
    keys.value = " ";
  });
  keys.addEventListener("keydown", (event) => {
    if (event.key !== "Enter" && event.key !== "Escape") return;
    event.preventDefault();
    typeKey(event.key, event.key);
  });
  /** Raises the touch keyboard for chat. A phone shows it only from inside the player's own tap. */
  const raiseKeyboard = () => {
    if (!touching || !game.text_entry()) return;
    keys.value = " ";
    keys.focus({ preventScroll: true });
  };
  canvas.addEventListener("pointerup", raiseKeyboard);
  // The game closes its screens when its canvas loses focus. Focus passing to the keyboard's
  // field and back is the game still in use, so the game is not told of it.
  for (const name of ["blur", "focus"]) {
    canvas.addEventListener(name, (event) => { if (event.relatedTarget === keys) event.stopImmediatePropagation(); }, true);
  }
  element("link-dismiss").onclick = () => show("link", false);
  element("link-open").onclick = () => show("link", false);
  /**
   * What the game asks of its page each frame: a screen over the world needs the pointer free and
   * gives it back when it closes, the touch controls' menu button opens this page's pause screen,
   * and a chat link the player confirmed is offered as a link here, since only a click of the
   * page's own may open a window.
   */
  const watchGame = () => {
    requestAnimationFrame(watchGame);
    if (!session) return;
    const open = game.screen_open();
    if (open !== screen) {
      screen = open;
      const locked = document.pointerLockElement === canvas;
      if (open) {
        recapture = locked;
        if (locked) document.exitPointerLock();
        raiseKeyboard();
      } else {
        if (document.activeElement === keys) canvas.focus({ preventScroll: true });
        if (recapture && !touching) canvas.requestPointerLock?.()?.catch(() => {});
      }
      show("paused", !open && !touching && document.pointerLockElement !== canvas);
    } else if (open && touching && game.text_entry() !== (document.activeElement === keys)) {
      // Chat opened or closed within a screen: the keyboard follows where a gesture allows
      if (game.text_entry()) raiseKeyboard();
      else canvas.focus({ preventScroll: true });
    }
    if (game.take_menu_request()) show("pause", true);
    const link = game.take_link_request();
    if (link) {
      try {
        const url = new URL(link);
        if (url.protocol === "https:" || url.protocol === "http:") {
          element("link-open").href = url.href;
          element("link-host").textContent = url.host;
          show("link", true);
        }
      } catch {
        // A link that is not a web address is not offered
      }
    }
  };
  requestAnimationFrame(watchGame);
  element("resume").onclick = () => {
    show("pause", false);
    canvas.focus({ preventScroll: true });
  };
  element("pause-leave").onclick = () => {
    game.disconnect();
    leave();
  };

  element("sign-in").onclick = () => {
    error();
    try {
      page.sign_in();
      signingIn = true;
    } catch (failure) {
      error(failure.message);
    }
    account();
  };
  element("cancel-sign-in").onclick = () => {
    try {
      page.cancel_sign_in();
    } catch (failure) {
      error(failure.message);
    }
    signingIn = false;
    account({ state: "signed_out" });
  };
  element("sign-out").onclick = () => {
    try {
      page.sign_out();
    } catch (failure) {
      error(failure.message);
    }
  };
  element("join-form").onsubmit = (event) => {
    event.preventDefault();
    const address = element("server").value.trim();
    if (!address) return error("Enter a server address");
    error();
    try {
      game.join(page, address);
    } catch (failure) {
      return error(failure.message);
    }
    rememberServer(address);
    refusal = "";
    session = true;
    show("scrim", false);
    show("paused", !touching);
    progress("Connecting to the server");
    canvas.focus();
  };
  element("disconnect").onclick = () => {
    game.disconnect();
    leave();
  };

  show("loading", false);
  show("launcher", true);
  account();
  drawRecent();
  element("server").value = recentServers()[0] ?? "";
  element("server").focus();
}

main().catch((failure) => fatal(failure instanceof Error ? failure.message : String(failure)));
