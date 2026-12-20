"use strict";

(() => {
  const STORAGE_KEY = "ipa-publisher-theme";
  const MODES = ["auto", "light", "dark"];
  const LABELS = { auto: "自动", light: "白天", dark: "夜间" };
  const THEME_COLORS = { light: "#f5f5f7", dark: "#0b0b0d" };
  const systemTheme = window.matchMedia("(prefers-color-scheme: dark)");
  const root = document.documentElement;
  let mode = readMode();

  applyMode(mode, false);

  if (typeof systemTheme.addEventListener === "function") {
    systemTheme.addEventListener("change", handleSystemThemeChange);
  } else if (typeof systemTheme.addListener === "function") {
    systemTheme.addListener(handleSystemThemeChange);
  }

  window.addEventListener("storage", (event) => {
    if (event.key !== STORAGE_KEY) {
      return;
    }
    mode = normalizeMode(event.newValue);
    applyMode(mode, false);
  });

  document.addEventListener("DOMContentLoaded", () => {
    document.querySelectorAll("[data-theme-toggle]").forEach((button) => {
      button.addEventListener("click", cycleTheme);
    });
    updateButtons();
  });

  function readMode() {
    try {
      return normalizeMode(window.localStorage.getItem(STORAGE_KEY));
    } catch (_) {
      return "auto";
    }
  }

  function normalizeMode(value) {
    return MODES.includes(value) ? value : "auto";
  }

  function resolvedTheme() {
    return mode === "auto" ? (systemTheme.matches ? "dark" : "light") : mode;
  }

  function cycleTheme() {
    const index = MODES.indexOf(mode);
    mode = MODES[(index + 1) % MODES.length];
    applyMode(mode, true);
  }

  function applyMode(nextMode, persist) {
    mode = normalizeMode(nextMode);
    if (mode === "auto") {
      root.removeAttribute("data-theme");
      root.style.colorScheme = "light dark";
    } else {
      root.setAttribute("data-theme", mode);
      root.style.colorScheme = mode;
    }

    if (persist) {
      try {
        window.localStorage.setItem(STORAGE_KEY, mode);
      } catch (_) {
        // Theme still works when storage is unavailable (for example, private mode).
      }
    }

    updateThemeColor();
    updateButtons();
  }

  function updateThemeColor() {
    const themeColor = document.querySelector('meta[name="theme-color"]');
    if (themeColor) {
      themeColor.setAttribute("content", THEME_COLORS[resolvedTheme()]);
    }
  }

  function updateButtons() {
    document.querySelectorAll("[data-theme-toggle]").forEach((button) => {
      const label = LABELS[mode];
      button.dataset.mode = mode;
      button.setAttribute("aria-label", `主题：${label}。点击切换主题`);
      button.setAttribute("title", `当前主题：${label}`);
      const labelElement = button.querySelector(".theme-label");
      if (labelElement) {
        labelElement.textContent = label;
      }
    });
  }

  function handleSystemThemeChange() {
    if (mode === "auto") {
      updateThemeColor();
    }
  }
})();
