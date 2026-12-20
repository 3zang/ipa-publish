"use strict";

(() => {
  const basePath = document.body?.dataset.basePath || "";
  const appId = document.body?.dataset.appId || "";
  const route = (value) => basePath + value;

  document.addEventListener("DOMContentLoaded", () => {
    const button = document.querySelector(".install-action");
    if (!button || !appId) {
      return;
    }
    button.addEventListener("click", () => {
      fetch(route(`/api/install/${encodeURIComponent(appId)}`), {
        method: "POST",
        headers: { "Accept": "application/json" },
        cache: "no-store",
        keepalive: true
      }).catch(() => {});
    });
  });
})();
