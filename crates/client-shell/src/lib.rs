//! Menu input, launcher services, desktop settings and Discord presence.
#[cfg(not(target_arch = "wasm32"))]
pub mod discord_presence;
#[cfg(not(target_arch = "wasm32"))]
pub mod fullscreen;
pub mod input_activity;
#[cfg(target_os = "ios")]
mod ios_scene;
#[cfg(not(target_arch = "wasm32"))]
pub mod local_worlds;
#[cfg(not(target_arch = "wasm32"))]
pub mod menu;
// The browser has no menu; the screens over a world still name one (see browser_menu.rs).
#[cfg(target_arch = "wasm32")]
#[path = "browser_menu.rs"]
pub mod menu;
#[cfg(not(target_arch = "wasm32"))]
mod mobile_input;
pub mod physical_input;
pub mod platform_text;
pub mod player_skin;
#[cfg(not(target_arch = "wasm32"))]
mod plugin;
#[cfg(not(target_arch = "wasm32"))]
pub mod presence_target;
pub mod screen_policy;
#[cfg(not(target_arch = "wasm32"))]
pub mod settings_runtime;
#[cfg(not(target_arch = "wasm32"))]
pub mod touch_travel;
pub mod ui_resources;
#[cfg(not(target_arch = "wasm32"))]
pub use plugin::ClientShellPlugin;
