//! Publishes canvas samples to the shared gameplay input owners.
use crate::{runtime::world, semantic_controls};
use bevy::{
    input::touch::{TouchInput, TouchPhase, Touches},
    prelude::*,
    window::PrimaryWindow,
};
use client_shell::ui_resources::UiPresentationResource;

/// In-memory settings used by gameplay until a menu host replaces them.
#[derive(Resource, Default)]
pub(crate) struct BrowserOptions(
    pub(crate) std::sync::Arc<launcher::menu::settings_options::SettingsOptions>,
);

/// Canvas observations owned by the DOM edge, sampled once per game update.
pub(crate) struct InputSource(pub Box<dyn FnMut() -> semantic_input::DeviceFrame>);

/// Whether the canvas owns the device sample used by this gameplay frame.
#[derive(Resource, Default)]
pub(crate) struct CanvasCapture(bool);

/// Whether the canvas held pointer lock when it was last sampled, which is a mouse at play.
#[derive(Resource, Default)]
pub(crate) struct PointerCaptured(bool);

/// Chooses between the touch controls and the mouse by which the player last used, as a device
/// with both does: a finger's press on the game shows the controls, and capturing the mouse puts
/// them away. It runs before the touch driver, so the press that shows them also lands on them.
pub(crate) fn arbitrate_touch_controls(
    mut touch_input: MessageReader<TouchInput>,
    captured: Res<PointerCaptured>,
    mut presentation: ResMut<UiPresentationResource>,
) {
    // Every start is read each frame, so one that loses to the mouse cannot win a later frame.
    let started = touch_input
        .read()
        .filter(|touch| touch.phase == TouchPhase::Started)
        .count()
        > 0;
    let enabled = match (captured.0, started) {
        (true, _) => false,
        (false, true) => true,
        (false, false) => return,
    };
    if presentation.touch_controls_enabled() != enabled {
        presentation.enable_touch_controls(enabled);
    }
}

/// Publishes UI ownership and canvas capture for every gameplay input consumer.
pub(crate) fn screen_focus(
    capture: Res<CanvasCapture>,
    player: Res<client_state::PlayerRuntime>,
    ui: Res<client_shell::ui_resources::UiRuntimeResource>,
    presentation: Res<client_shell::ui_resources::UiPresentationResource>,
    world: Res<world::ClientWorld>,
    #[cfg(target_arch = "wasm32")] owner: Res<client_shell::ui_resources::FrameInputOwner>,
    mut focus: ResMut<client_state::ScreenFocus>,
) {
    #[cfg(target_arch = "wasm32")]
    {
        let open = world.stream.is_some() && ui.ui_focused(&player);
        crate::browser::set_screen_open(open);
        // Signs and command blocks are text from the moment they open.
        let editor = matches!(
            owner.0,
            client_ui::ui_runtime::scene_stack::Scene::SignEditor
                | client_ui::ui_runtime::scene_stack::Scene::CommandBlock
        );
        crate::browser::set_text_entry(open && (ui.text_entry_focused() || editor));
    }
    let focused =
        ui.ui_focused(&player) || presentation.loading_stage().is_some() || world.stream.is_none();
    focus.set_if_neq(client_state::ScreenFocus {
        ui_focused: focused,
        absorbs_input: focused || !capture.0,
        steals_mouse: Some(focused),
        ..Default::default()
    });
}

/// The touch state `sample_input` adds to the canvas sample; absent where no touch driver runs.
#[derive(bevy::ecs::system::SystemParam)]
pub(crate) struct TouchSample<'w, 's> {
    touches: Option<Res<'w, Touches>>,
    targets: Option<ResMut<'w, semantic_controls::SemanticTouchTargets>>,
    presentation: Option<Res<'w, UiPresentationResource>>,
    window: Option<Single<'w, 's, &'static Window, With<PrimaryWindow>>>,
    pointer: Option<ResMut<'w, PointerCaptured>>,
}

/// Samples the browser canvas without also collecting the native physical input source.
pub(crate) fn sample_input(
    mut source: NonSendMut<InputSource>,
    mut capture: ResMut<CanvasCapture>,
    mut pending: ResMut<semantic_controls::PendingDeviceFrame>,
    world: Res<world::ClientWorld>,
    options: Res<BrowserOptions>,
    mut controls: ResMut<client_state::GameplayScreenControls>,
    touch: TouchSample,
) {
    let mut frame = (source.0)();
    let TouchSample {
        touches,
        targets,
        presentation,
        window,
        pointer,
    } = touch;
    if let Some(mut pointer) = pointer {
        pointer.0 = !frame.window_focus_lost;
    }
    if let (Some(touches), Some(mut targets)) = (touches, targets) {
        let shown = presentation.is_some_and(|view| view.touch_controls_enabled());
        match window.filter(|window| shown && window.focused) {
            // Fingers need no pointer lock: the canvas under them is the capture. The mouse and
            // keys are left out while they play, as the native client leaves them out.
            Some(window) => {
                let size = [window.width().max(1.0), window.height().max(1.0)];
                let (sampled_touches, touch_presses, _) =
                    semantic_controls::sample_touch_contacts(&touches, &mut targets, size);
                frame.touches = sampled_touches;
                frame.touch_presses = touch_presses;
                frame.keyboard_mouse = None;
                frame.window_focus_lost = false;
            }
            None => targets.release_all(),
        }
    }
    frame.window_focus_lost |= world.stream.is_none();
    capture.0 = !frame.window_focus_lost;
    let pressed = |control| match control {
        semantic_input::PhysicalControl::KeyboardUsage(key) => frame
            .keyboard_mouse
            .as_ref()
            .is_some_and(|keyboard| keyboard.key_edges.pressed.contains(&key)),
        semantic_input::PhysicalControl::MouseButton(button) => frame
            .keyboard_mouse
            .as_ref()
            .is_some_and(|keyboard| keyboard.mouse_edges.pressed.contains(&button)),
        _ => false,
    };
    let binding = launcher::menu::settings_options::BindingId::PickItem;
    controls.pick_block_pressed = !frame.window_focus_lost
        && [
            options.0.named_key_control(binding),
            options.0.secondary_key_control(binding),
        ]
        .into_iter()
        .flatten()
        .any(pressed);
    controls.pick_block_with_data = !frame.window_focus_lost
        && frame
            .keyboard_mouse
            .as_ref()
            .is_some_and(|keyboard| keyboard.modifiers.control);
    controls.hide_hud = options
        .0
        .value(launcher::menu::settings_options::SettingId::HideHud)
        != 0;
    pending.replace(frame);
}

#[cfg(test)]
mod tests;
