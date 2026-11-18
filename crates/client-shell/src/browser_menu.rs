//! The menu as the browser build has it, which is none.
//!
//! The native menu owns the launcher's services, files and settings storage, and a browser page
//! does the launcher's work itself, so that module is left out of wasm32. The screens that play
//! over a world, the inventory and chat among them, are shared code that asks an optional menu
//! what is bound to a control and whether it covers them. This module gives them the same names
//! with no menu behind them: [`MenuRuntime`] is never a resource here, so every reader takes its
//! path for an absent menu, and the control bindings are the real ones reading the defaults.

use std::{convert::Infallible, sync::Arc};

use bevy::prelude::Resource;
use client_ui::ui_runtime::presentation::forms::scene_policy::MenuScene;
use launcher::menu::{MenuAction, MenuScreen, MenuView, settings_options::SettingsOptions};

#[path = "menu/input/clipboard.rs"]
mod clipboard;
pub use clipboard::MenuClipboard;

#[path = "browser_menu_settings.rs"]
pub mod settings_options;

/// A menu that cannot exist: no value of it can be made, so what would need one is never run.
#[derive(Resource)]
pub struct MenuRuntime {
    settings_options: Arc<SettingsOptions>,
    never: Infallible,
}

impl MenuRuntime {
    pub fn is_visible(&self) -> bool {
        match self.never {}
    }

    pub fn uses_panorama(&self) -> bool {
        match self.never {}
    }

    pub fn activate(&mut self, _: MenuAction) {
        match self.never {}
    }

    pub fn open_chat_settings(&mut self) {
        match self.never {}
    }

    pub fn screen(&self) -> MenuScreen {
        match self.never {}
    }

    pub fn settings_section(&self) -> Option<launcher::menu::settings_sections::SettingSection> {
        match self.never {}
    }

    pub fn settings_snapshot(&self) -> (Arc<SettingsOptions>, Option<u16>) {
        match self.never {}
    }

    pub fn press_toast(&mut self, _: ui::ToastPress) -> bool {
        match self.never {}
    }
}

impl MenuScene for MenuRuntime {
    fn is_visible(&self) -> bool {
        match self.never {}
    }

    fn view(&self) -> MenuView {
        match self.never {}
    }

    fn scene(&self) -> Option<MenuScreen> {
        match self.never {}
    }

    fn over_world(&self) -> bool {
        match self.never {}
    }

    fn uses_panorama(&self) -> bool {
        match self.never {}
    }
}
