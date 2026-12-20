//! App systems driving client-ui; the app retains system ordering and services.
use bevy::prelude::DetectChangesMut;
use client_shell::ui_resources::UiRuntimeResource;
use client_ui::ui_runtime::UiRuntime;
use client_ui::ui_runtime::inventory_drag;
pub mod command_block;
pub(crate) mod data_driven;
// A browser has no dressing room to give the wheel its emotes, so the wheel is not driven there.
#[cfg(not(target_arch = "wasm32"))]
pub(crate) mod emotes;
pub mod forms;
pub(crate) mod gameplay_touch;
#[cfg(not(target_arch = "wasm32"))]
pub(crate) mod idle_screens;
pub(crate) mod input_owner;
pub mod interaction;
pub(crate) mod mob_effects;
pub(crate) mod outbound;
pub(crate) mod platform_back;
pub mod presentation;
pub mod scene_stack;
pub mod sign_editor;
pub(crate) mod touch_pointer;

pub(crate) use command_block::drive_command_block;
pub(crate) use forms::{drive_server_form_input, flush_server_form_network};
pub(crate) use interaction::{
    drive_chat_keyboard_input, drive_chat_ui_actions, drive_inventory_ui_actions,
    inventory::drive_world_inventory_keys,
};
pub(crate) use sign_editor::drive_sign_editor;

#[cfg(test)]
pub(crate) mod tests;

/// Drains inventory ingress before movement and UI observations at the existing phase.
pub(crate) fn drain_inventory_authority(
    mut player_runtime: bevy::prelude::ResMut<client_state::PlayerRuntime>,
    mut runtime: bevy::prelude::ResMut<UiRuntimeResource>,
) {
    if runtime
        .bypass_change_detection()
        .drain_pending_inventory(player_runtime.bypass_change_detection())
    {
        runtime.set_changed();
        player_runtime.set_changed();
    }
}
