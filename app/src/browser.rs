//! Browser application composition over the client's shared renderer and world owners.

use assets::carriers::startup::delivery::StartupCarriers;
use bevy::{
    anti_alias::AntiAliasPlugin,
    post_process::PostProcessPlugin,
    prelude::{App, DefaultPlugins, PluginGroup, Window, default},
    render::{RenderPlugin, settings::RenderCreation},
    window::WindowPlugin,
};

thread_local! {
    static STARTED: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
    static MENU_REQUESTED: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
    static SCREEN_OPEN: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
    static TEXT_ENTRY: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
    static LINK_REQUESTED: std::cell::RefCell<Option<String>> =
        const { std::cell::RefCell::new(None) };
}

/// Records whether a screen such as the inventory or chat is open over the world. The page
/// follows it: a screen needs the pointer free to click with, and the world needs it captured.
pub(crate) fn set_screen_open(open: bool) {
    SCREEN_OPEN.with(|state| state.set(open));
}

/// Whether a screen is open over the world, as of the last frame.
pub fn screen_open() -> bool {
    SCREEN_OPEN.with(std::cell::Cell::get)
}

/// Records whether the open screen is taking typed text, as chat does. A touch device shows a
/// keyboard only for a text field of the page's, so the page keeps one focused meanwhile.
pub(crate) fn set_text_entry(typing: bool) {
    TEXT_ENTRY.with(|state| state.set(typing));
}

/// Whether the open screen is taking typed text, as of the last frame.
pub fn text_entry() -> bool {
    TEXT_ENTRY.with(std::cell::Cell::get)
}

/// Records a chat link the player confirmed, for the page to offer as a link of its own.
pub(crate) fn request_link(url: String) {
    LINK_REQUESTED.with(|requested| *requested.borrow_mut() = Some(url));
}

/// Takes the chat link the player last confirmed.
pub fn take_link_request() -> Option<String> {
    LINK_REQUESTED.with(|requested| requested.borrow_mut().take())
}

/// Records a press of the touch controls' menu button. The browser has no menu over the world,
/// so the page answers the press with its own pause screen.
pub(crate) fn request_menu() {
    MENU_REQUESTED.with(|requested| requested.set(true));
}

/// Takes a pending press of the touch controls' menu button.
pub fn take_menu_request() -> bool {
    MENU_REQUESTED.with(|requested| requested.replace(false))
}

mod frame;
pub(crate) mod jobs;
mod session;
mod startup;
pub use session::{Event, Host};

/// Starts the renderer on an existing canvas, retaining the verified world inputs.
pub fn run(
    startup: StartupCarriers,
    canvas: String,
    identity: protocol::ClientRandomId,
    input: Box<dyn FnMut() -> semantic_input::DeviceFrame>,
    audio: Option<client_audio::audio::SoundBank>,
    output: client_audio::named_audio::AudioDevice,
) -> anyhow::Result<Host> {
    anyhow::ensure!(
        !STARTED.with(std::cell::Cell::get),
        "The client is already started; reload the page to restart it"
    );
    let mut settings = bevy::render::settings::WgpuSettings::default();
    render::device_settings::configure(&mut settings);
    let mut app = App::new();
    let (host, commands) = startup::install(&mut app, startup, identity, audio, output)?;
    STARTED.with(|started| started.set(true));
    app.add_plugins(
        DefaultPlugins
            .set(WindowPlugin {
                primary_window: Some(Window {
                    canvas: Some(canvas),
                    fit_canvas_to_parent: true,
                    prevent_default_event_handling: false,
                    ..default()
                }),
                ..default()
            })
            .set(RenderPlugin {
                render_creation: RenderCreation::Automatic(Box::new(settings)),
                ..default()
            })
            .disable::<AntiAliasPlugin>()
            .add_before::<PostProcessPlugin>(render::ClientPostProcessPlugin)
            .add_before::<PostProcessPlugin>(render::StockSystemsPlugin)
            .disable::<PostProcessPlugin>(),
    );
    app.insert_non_send(commands)
        .insert_non_send(crate::browser_input::InputSource(input))
        .add_plugins((
            render::ActorRenderPlugin,
            render::AtmospherePlugin,
            render::ChunkRenderPlugin::with_budget(
                client_runtime::publication::PublicationController::new(
                    render_api::PublicationServiceConfig::DEFAULT,
                )
                .budget(),
            ),
            crate::camera::FlyCameraPlugin::default(),
            render::UiRenderPlugin,
            render::ViewmodelRenderPlugin,
            render::HandRigRenderPlugin,
            render::DroppedItemRenderPlugin,
            render::ScreenOverlayRenderPlugin,
            render::AimAssistHighlightPlugin,
            render::ParticleRenderPlugin,
            render::BlockEntityRenderPlugin,
            render::EntityShadowRenderPlugin,
        ))
        .add_plugins((
            render::DepthSmaaPlugin,
            render::motion_blur::CameraMotionBlurPlugin,
            render::startup_presentation::StartupPresentationPlugin,
        ));
    frame::configure(&mut app);
    let exit = app.run();
    anyhow::ensure!(!exit.is_error(), "browser client stopped with an error");
    Ok(host)
}

/// Formats a protocol-validated transfer through the shared session address owner.
pub fn transfer_address(host: &str, port: u16) -> String {
    client_runtime::session::format_transfer_address(host, port)
}

/// Browser-owned drivers for the world's and UI's existing bounded work queues.
#[derive(Default)]
pub struct Jobs {
    world: chunk_pipeline::jobs::WorldJobDriver,
    images: ui_engine::atlas::jobs::ImageJobDriver,
    ui: client_ui::browser_jobs::Driver,
    next: usize,
}

impl Jobs {
    /// Runs at most one finite job after the host yields; returns whether work was performed.
    pub fn run_one(&mut self, now: std::time::Duration) -> bool {
        let now = simulation_clock::Moment::from_elapsed(now);
        self.world.observe(now);
        let drivers: &[fn(&mut Self, simulation_clock::Moment) -> bool] = &[
            |jobs, now| jobs.world.run_one(now),
            |jobs, _| jobs.images.run_one(),
            |_, _| client_world::browser_jobs::run_one(),
            |_, _| actor_animation::run_browser_job(),
            |jobs, _| jobs.ui.run_one(),
            |_, _| render::browser_jobs::run_one(),
            |_, _| client_runtime::browser_jobs::run_one(),
            |_, _| jobs::run_one(),
        ];
        for _ in drivers {
            let driver = drivers[self.next];
            self.next = (self.next + 1) % drivers.len();
            if driver(self, now) {
                return true;
            }
        }
        false
    }
}
