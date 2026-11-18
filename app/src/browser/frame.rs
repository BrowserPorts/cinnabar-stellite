//! Browser edge sampling and registration of existing production gameplay systems.
use crate::{
    runtime::{network, world},
    semantic_controls,
};
use bevy::prelude::*;
use client_state::ClientFrameSet;

use crate::browser_input::{
    CanvasCapture, PointerCaptured, arbitrate_touch_controls, sample_input, screen_focus,
};

/// Installs production owners in the same authority, simulation and publication phases.
pub(super) fn configure(app: &mut App) {
    crate::primitive_shapes::configure(app);
    use crate::ui_runtime::presentation::{
        observe_mount_jump_input, prepare_ui_runtime, publish_ui_runtime,
    };
    crate::game_frame::configure_client_frame_schedule(app);
    crate::game_frame::configure_world(app);
    crate::melee::server_swings::configure(app);
    app.init_resource::<CanvasCapture>();
    app.init_resource::<PointerCaptured>();
    app.init_resource::<client_shell::ui_resources::FrameInputOwner>();
    app.init_resource::<crate::ui_runtime::touch_pointer::UiPointerSource>();
    app.init_resource::<crate::ui_runtime::touch_pointer::UiTouchStarts>();
    // One finger drives the pointer of a screen that reads only a pointer, such as the inventory.
    app.add_systems(
        PreUpdate,
        crate::ui_runtime::touch_pointer::emulate_ui_pointer
            .before(bevy::input::InputSystems)
            .run_if(
                |presentation: Res<client_shell::ui_resources::UiPresentationResource>| {
                    presentation.touch_controls_enabled()
                },
            ),
    );
    app.add_plugins((
        client_runtime::ClientRuntimePlugin::<network::resource_packs::PackApplication>::default(),
        client_presentation::ClientPresentationPlugin,
        client_interaction::ClientInteractionPlugin,
    ))
    .init_resource::<crate::acceptance::AcceptanceRun>()
    .init_resource::<client_interaction::movement::LocomotionState>()
    .init_resource::<world::WorldStreamFramePoll>()
    .init_resource::<client_state::ScreenInputConsumed>()
    .init_resource::<crate::ui_runtime::presentation::publish::PreparedUiPublication>()
    .init_resource::<crate::melee::MeleeTarget>()
    .init_resource::<client_presentation::server_camera::ServerCameraInstructions>()
    .init_resource::<client_presentation::local_player_camera_receipt::CameraPublicationAttempt>()
    .add_message::<client_audio::audio_ingress::SequencedAudioEvent>()
    .add_observer(crate::runtime::visibility::apply_added_chunk_visibility)
    .add_observer(crate::runtime::visibility::remove_chunk_visibility)
    .add_systems(
        Startup,
        (
            network::initialize_overlay_texture_limit,
            network::initialize_actor_geometry_budget,
        ),
    )
    // The native order: the touch driver gives each finger its control before the frame that
    // carries the contacts is sampled.
    .add_systems(
        Update,
        (
            arbitrate_touch_controls,
            crate::ui_runtime::gameplay_touch::drive_gameplay_touch_targets,
            sample_input,
        )
            .chain()
            .in_set(ClientFrameSet::RawInput),
    )
    .add_systems(
        Update,
        semantic_controls::route_semantic_input.in_set(ClientFrameSet::SemanticSample),
    )
    .add_systems(
        Update,
        (
            super::session::apply_commands,
            network::receive_network_events,
            super::session::observe_terminal,
            world::reconcile_world_stream_before_physics,
            crate::ui_runtime::outbound::reconcile_mining_inventory,
            world::drain_committed_ui_before_authority,
        )
            .chain()
            .before(ClientFrameSet::UiAuthority)
            .after(client_state::RuntimeFrameSet::PublicationBudget),
    )
    .add_systems(
        Update,
        // The native order for the screens the browser drives: the frame's owner is decided
        // before any screen reads input, and the world's own keys come last.
        (
            crate::ui_runtime::input_owner::decide_input_owner,
            crate::ui_runtime::scene_stack::close_scenes_on_player_hurt,
            crate::ui_runtime::drive_sign_editor,
            crate::ui_runtime::drive_command_block,
            crate::ui_runtime::drive_server_form_input,
            crate::ui_runtime::data_driven::drive_data_driven_input,
            crate::ui_runtime::mob_effects::drive_mob_effect_screen_input,
            crate::ui_runtime::drive_chat_ui_actions,
            crate::ui_runtime::drain_inventory_authority,
            crate::ui_runtime::drive_chat_keyboard_input,
            crate::ui_runtime::drive_inventory_ui_actions,
            screen_focus,
            semantic_controls::synchronize_semantic_input_authority,
            crate::ui_runtime::drive_world_inventory_keys,
        )
            .chain()
            .in_set(ClientFrameSet::UiAuthority),
    )
    .add_systems(
        Update,
        world::advance_dimension_transfer
            .after(ClientFrameSet::UiAuthority)
            .before(ClientFrameSet::SemanticFinalize),
    )
    .add_systems(
        Update,
        semantic_controls::finalize_semantic_input_after_ui_authority
            .in_set(ClientFrameSet::SemanticFinalize),
    )
    .add_systems(
        Update,
        crate::ui_runtime::flush_server_form_network.in_set(ClientFrameSet::NetworkSend),
    )
    .add_systems(
        Update,
        crate::hotbar::flush_hotbar_selection
            .in_set(client_state::ClientInteractionSet::HotbarSend)
            .after(ClientFrameSet::SemanticFinalize)
            .before(ClientFrameSet::ActorPreparation),
    )
    .add_systems(
        Update,
        crate::block_use::produce_block_use
            .after(ClientFrameSet::SemanticFinalize)
            .after(crate::hotbar::flush_hotbar_selection)
            .before(ClientFrameSet::Physics),
    )
    .add_systems(
        Update,
        crate::ui_runtime::presentation::dials::advance_dials
            .after(ClientFrameSet::Camera)
            .before(ClientFrameSet::ActorPreparation),
    )
    .add_systems(
        Update,
        (observe_mount_jump_input, prepare_ui_runtime)
            .chain()
            .in_set(ClientFrameSet::UiPreparation),
    )
    .add_systems(
        Update,
        publish_ui_runtime.in_set(ClientFrameSet::UiPublication),
    )
    .add_systems(
        Update,
        (
            world::camera_environment::update_camera_medium,
            crate::environment::update_atmosphere_frame,
            crate::environment::update_seasonal_foliage,
            crate::environment::update_precipitation_scene,
            crate::environment::update_lightning,
            crate::runtime::visibility::refresh_cave_visibility,
            crate::runtime::telemetry::update_visibility_diagnostics
                .after(render_scene::ChunkRenderApplySet),
        )
            .chain()
            .after(client_presentation::camera::FlyCameraUpdateSet),
    );
    crate::audio::configure(app);
    app.add_systems(
        Update,
        crate::ui_runtime::outbound::flush_chat_network
            .after(ClientFrameSet::UiAuthority)
            .before(ClientFrameSet::UiPreparation),
    );
    app.add_systems(
        Update,
        (
            crate::session_audio::drain_sequenced_audio_into_session,
            crate::named_audio::drain_live_named_audio,
        )
            .after(world::reconcile_world_stream_before_physics)
            .after(world::publication::drive_world_stream),
    );
}
