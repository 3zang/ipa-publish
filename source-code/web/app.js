"use strict";

(() => {
  const basePath = document.body?.dataset.basePath || "";
  const showFileDirectory = document.body?.dataset.showFiles !== "false";
  const route = (value) => basePath + value;
  const installPageRoute = (id) => basePath ? `${basePath}/${encodeURIComponent(id)}` : `/install/${encodeURIComponent(id)}`;

  const state = {
    apps: [],
    errors: [],
    query: "",
    loading: false,
    loadedOnce: false
  };

  const elements = {};
  let searchTimer = 0;

  document.addEventListener("DOMContentLoaded", init);

  function init() {
    Object.assign(elements, {
      appCount: document.getElementById("appCount"),
      issueCount: document.getElementById("issueCount"),
      totalInstallCount: document.getElementById("totalInstallCount"),
      serverAddress: document.getElementById("serverAddress"),
      resultSummary: document.getElementById("resultSummary"),
      searchInput: document.getElementById("searchInput"),
      searchShortcut: document.querySelector(".search-shortcut"),
      refreshButton: document.getElementById("refreshButton"),
      toolbarRefreshButton: document.getElementById("toolbarRefreshButton"),
      loadingState: document.getElementById("loadingState"),
      appGrid: document.getElementById("appGrid"),
      emptyState: document.getElementById("emptyState"),
      emptyTitle: document.getElementById("emptyTitle"),
      emptyMessage: document.getElementById("emptyMessage"),
      emptyAction: document.getElementById("emptyAction"),
      errorPanel: document.getElementById("errorPanel"),
      errorMessage: document.getElementById("errorMessage"),
      errorRetryButton: document.getElementById("errorRetryButton"),
      issuesPanel: document.getElementById("issuesPanel"),
      issueBadge: document.getElementById("issueBadge"),
      issueList: document.getElementById("issueList"),
      appCardTemplate: document.getElementById("appCardTemplate"),
      qrDialog: document.getElementById("qrDialog"),
      closeQrButton: document.getElementById("closeQrButton"),
      qrImage: document.getElementById("qrImage"),
      qrDialogTitle: document.getElementById("qrDialogTitle"),
      qrAppName: document.getElementById("qrAppName"),
      qrAppVersion: document.getElementById("qrAppVersion"),
      qrOpenLink: document.getElementById("qrOpenLink"),
      toast: document.getElementById("toast")
    });

    bindEvents();
    updateShortcutLabel();
    loadApps(false);
  }

  function bindEvents() {
    elements.searchInput.addEventListener("input", () => {
      window.clearTimeout(searchTimer);
      searchTimer = window.setTimeout(() => {
        state.query = elements.searchInput.value.trim();
        renderApps();
      }, 80);
    });

    elements.refreshButton.addEventListener("click", () => loadApps(true));
    elements.toolbarRefreshButton.addEventListener("click", () => loadApps(true));
    elements.errorRetryButton.addEventListener("click", () => loadApps(false));
    elements.closeQrButton.addEventListener("click", closeQrDialog);

    elements.qrDialog.addEventListener("click", (event) => {
      if (event.target === elements.qrDialog) {
        closeQrDialog();
      }
    });

    elements.qrDialog.addEventListener("close", () => {
      elements.qrImage.removeAttribute("src");
    });

    document.addEventListener("keydown", (event) => {
      const key = event.key.toLowerCase();
      if ((event.metaKey || event.ctrlKey) && key === "k") {
        event.preventDefault();
        elements.searchInput.focus();
        elements.searchInput.select();
      }
      if (key === "escape" && document.activeElement === elements.searchInput) {
        elements.searchInput.value = "";
        state.query = "";
        renderApps();
        elements.searchInput.blur();
      }
    });
  }

  function updateShortcutLabel() {
    const isMac = /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent);
    elements.searchShortcut.textContent = isMac ? "⌘ K" : "Ctrl K";
  }

  async function loadApps(showSuccessToast) {
    if (state.loading) {
      return;
    }
    state.loading = true;
    setBusy(true);
    hideError();
    showInitialLoading();

    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), 25000);

    try {
      const response = await fetch(route("/api/apps"), {
        cache: "no-store",
        headers: { "Accept": "application/json" },
        signal: controller.signal
      });

      let payload = null;
      try {
        payload = await response.json();
      } catch (_) {
        payload = null;
      }

      if (!response.ok) {
        const message = payload && typeof payload.error === "string" ? payload.error : `服务器返回 ${response.status}`;
        throw new Error(message);
      }
      if (!payload || !Array.isArray(payload.apps)) {
        throw new Error("服务器返回的数据格式不正确");
      }

      state.apps = payload.apps.filter((app) => app && typeof app === "object");
      state.errors = Array.isArray(payload.errors) ? payload.errors : [];
      state.loadedOnce = true;

      updateStats(payload);
      renderIssues();
      renderApps();

      if (showSuccessToast) {
        showToast(`扫描完成，共 ${state.apps.length} 个应用`);
      }
    } catch (error) {
      let message = "请确认服务仍在运行，并检查当前网络连接。";
      if (error && error.name === "AbortError") {
        message = "扫描超时，请稍后重试。若 IPA 文件较大，首次扫描可能需要更久。";
      } else if (error && error.message) {
        message = error.message;
      }
      showError(message);
    } finally {
      window.clearTimeout(timeout);
      state.loading = false;
      setBusy(false);
      elements.loadingState.hidden = true;
    }
  }

  function showInitialLoading() {
    if (state.apps.length === 0) {
      elements.loadingState.hidden = false;
      elements.appGrid.hidden = true;
      elements.emptyState.hidden = true;
    }
  }

  function setBusy(busy) {
    elements.refreshButton.disabled = busy;
    elements.toolbarRefreshButton.disabled = busy;
    elements.refreshButton.classList.toggle("is-loading", busy);
    elements.toolbarRefreshButton.classList.toggle("is-loading", busy);
    elements.appGrid.setAttribute("aria-busy", busy ? "true" : "false");
    if (busy && !state.loadedOnce) {
      elements.resultSummary.textContent = "正在扫描发布目录…";
    }
  }

  function updateStats(payload) {
    elements.appCount.textContent = String(state.apps.length);
    elements.issueCount.textContent = String(state.errors.length);
    elements.issueCount.closest(".stat").classList.toggle("has-issues", state.errors.length > 0);

    const totalInstallCount = Number.isFinite(Number(payload.totalInstallCount))
      ? Math.max(0, Math.trunc(Number(payload.totalInstallCount)))
      : state.apps.reduce((sum, app) => sum + normalizeCount(app.installCount), 0);
    if (elements.totalInstallCount) {
      elements.totalInstallCount.textContent = String(totalInstallCount);
    }

    const serverURL = typeof payload.serverUrl === "string" && payload.serverUrl ? payload.serverUrl : window.location.origin;
    const address = serverURL.replace(/\/+$/, "") + basePath + "/";
    elements.serverAddress.textContent = address.replace(/^https?:\/\//, "");
    elements.serverAddress.href = address;

    if (payload.generatedBy) {
      document.title = "IPA 发布器 · 局域网应用安装";
    }
  }

  function renderApps() {
    const query = normalize(state.query);
    const filtered = query === "" ? state.apps : state.apps.filter((app) => searchableText(app).includes(query));
    const fragment = document.createDocumentFragment();

    for (const app of filtered) {
      fragment.appendChild(createAppCard(app));
    }
    elements.appGrid.replaceChildren(fragment);

    const hasApps = state.apps.length > 0;
    const hasResults = filtered.length > 0;
    elements.appGrid.hidden = !hasResults;
    elements.emptyState.hidden = hasResults || !state.loadedOnce;

    if (!hasApps && state.loadedOnce) {
      elements.emptyTitle.textContent = "发布目录中还没有 IPA";
      elements.emptyMessage.textContent = "把 .ipa 文件放入配置的发布目录，然后点击“重新扫描”。";
      if (elements.emptyAction) {
        elements.emptyAction.hidden = !showFileDirectory;
      }
    } else if (hasApps && !hasResults) {
      elements.emptyTitle.textContent = "没有匹配的应用";
      elements.emptyMessage.textContent = "试试应用名称、Bundle ID、版本号或文件路径中的其他关键词。";
      if (elements.emptyAction) {
        elements.emptyAction.hidden = true;
      }
    }

    updateResultSummary(filtered.length);
  }

  function createAppCard(app) {
    const fragment = elements.appCardTemplate.content.cloneNode(true);
    const card = fragment.querySelector(".app-card");
    const icon = fragment.querySelector(".app-icon");
    const name = textValue(app.name, "未命名应用");
    const bundleID = textValue(app.bundleId, "未知 Bundle ID");
    const version = textValue(app.version, "未知版本");
    const build = textValue(app.buildVersion, "");
    const fileName = textValue(app.fileName, "");
    const relativePath = textValue(app.relativePath, fileName || "未提供路径");
    const id = textValue(app.id, "");

    card.dataset.appId = id;
    icon.src = textValue(app.iconUrl, id ? route(`/icon/${encodeURIComponent(id)}.png`) : route("/assets/favicon.svg"));
    icon.alt = `${name} 图标`;
    icon.addEventListener("error", () => {
      icon.src = route("/assets/favicon.svg");
    }, { once: true });

    fragment.querySelector(".app-name").textContent = name;
    const versionSuffix = build && build !== version ? ` (${build})` : "";
    fragment.querySelector(".app-version").textContent = `版本 ${version}${versionSuffix}`;
    fragment.querySelector(".app-bundle").textContent = bundleID;
    fragment.querySelector(".app-bundle").title = bundleID;
    fragment.querySelector(".app-size").textContent = formatBytes(app.size);
    fragment.querySelector(".app-os").textContent = app.minimumOS ? `iOS ${app.minimumOS}` : "未指定";
    const installCount = fragment.querySelector(".app-install-count");
    installCount.textContent = String(normalizeCount(app.installCount));

    const path = fragment.querySelector(".app-path");
    path.textContent = relativePath;
    path.title = relativePath;

    const install = fragment.querySelector(".app-install");
    install.href = textValue(app.installUrl, id ? installPageRoute(id) : "#");
    install.setAttribute("aria-label", `安装 ${name}`);
    install.addEventListener("click", () => recordInstall(id, installCount));

    const qrButton = fragment.querySelector(".app-qr");
    qrButton.addEventListener("click", () => openQrDialog(app));
    qrButton.setAttribute("aria-label", `显示 ${name} 的安装二维码`);

    return fragment;
  }

  function recordInstall(appId, countElement) {
    if (!appId) {
      return;
    }
    fetch(route(`/api/install/${encodeURIComponent(appId)}`), {
      method: "POST",
      headers: { "Accept": "application/json" },
      cache: "no-store",
      keepalive: true
    })
      .then(async (response) => {
        if (!response.ok) {
          return;
        }
        const payload = await response.json().catch(() => null);
        if (!payload) {
          return;
        }
        const count = normalizeCount(payload.installCount);
        if (countElement) {
          countElement.textContent = String(Math.max(normalizeCount(countElement.textContent), count));
        }
        const app = state.apps.find((item) => item && item.id === appId);
        if (app) {
          app.installCount = count;
        }
        if (elements.totalInstallCount) {
          const total = normalizeCount(payload.totalInstallCount);
          elements.totalInstallCount.textContent = String(Math.max(normalizeCount(elements.totalInstallCount.textContent), total));
        }
      })
      .catch(() => {});
  }

  function openQrDialog(app) {
    const name = textValue(app.name, "未命名应用");
    const version = textValue(app.version, "未知版本");
    const build = textValue(app.buildVersion, "");
    const id = textValue(app.id, "");
    const installPage = textValue(app.installPageUrl, id ? installPageRoute(id) : route("/"));

    elements.qrImage.src = textValue(app.qrCodeUrl, id ? route(`/qr/${encodeURIComponent(id)}.png`) : route("/assets/favicon.svg"));
    elements.qrImage.alt = `${name} 的安装二维码`;
    elements.qrDialogTitle.textContent = "扫码安装";
    elements.qrAppName.textContent = name;
    elements.qrAppVersion.textContent = `版本 ${version}${build && build !== version ? ` (${build})` : ""}`;
    elements.qrOpenLink.href = installPage;

    if (typeof elements.qrDialog.showModal === "function") {
      if (!elements.qrDialog.open) {
        elements.qrDialog.showModal();
      }
    } else {
      elements.qrDialog.setAttribute("open", "");
    }
    elements.closeQrButton.focus();
  }

  function closeQrDialog() {
    if (typeof elements.qrDialog.close === "function" && elements.qrDialog.open) {
      elements.qrDialog.close();
    } else {
      elements.qrDialog.removeAttribute("open");
      elements.qrImage.removeAttribute("src");
    }
  }

  function renderIssues() {
    const issues = state.errors.filter((issue) => issue && (issue.file || issue.message));
    elements.issuesPanel.hidden = issues.length === 0;
    elements.issueBadge.textContent = String(issues.length);
    const fragment = document.createDocumentFragment();

    for (const issue of issues) {
      const item = document.createElement("li");
      const file = document.createElement("strong");
      const message = document.createElement("span");
      file.textContent = textValue(issue.file, "未知文件");
      message.textContent = textValue(issue.message, "无法解析此文件");
      item.append(file, message);
      fragment.appendChild(item);
    }
    elements.issueList.replaceChildren(fragment);
  }

  function updateResultSummary(filteredCount) {
    if (!state.loadedOnce) {
      elements.resultSummary.textContent = "正在扫描发布目录…";
      return;
    }
    if (normalize(state.query) !== "") {
      elements.resultSummary.textContent = `显示 ${filteredCount} / ${state.apps.length} 个应用`;
      return;
    }
    const suffix = state.errors.length > 0 ? ` · ${state.errors.length} 个文件未解析` : "";
    elements.resultSummary.textContent = `${state.apps.length} 个应用${suffix}`;
  }

  function showError(message) {
    elements.errorMessage.textContent = message;
    elements.errorPanel.hidden = false;
    elements.resultSummary.textContent = "扫描失败";
    if (state.apps.length === 0) {
      elements.emptyState.hidden = true;
      elements.appGrid.hidden = true;
    }
  }

  function hideError() {
    elements.errorPanel.hidden = true;
  }

  function showToast(message) {
    elements.toast.textContent = message;
    elements.toast.classList.add("is-visible");
    window.clearTimeout(showToast.timer);
    showToast.timer = window.setTimeout(() => {
      elements.toast.classList.remove("is-visible");
    }, 2600);
  }

  function searchableText(app) {
    return normalize([
      app.name,
      app.bundleId,
      app.version,
      app.buildVersion,
      app.relativePath,
      app.fileName
    ].filter(Boolean).join(" "));
  }

  function normalize(value) {
    return String(value || "").trim().toLocaleLowerCase("zh-CN");
  }

  function textValue(value, fallback) {
    return typeof value === "string" && value.trim() ? value.trim() : fallback;
  }

  function normalizeCount(value) {
    const count = Number(value);
    return Number.isFinite(count) && count > 0 ? Math.trunc(count) : 0;
  }

  function formatBytes(value) {
    const bytes = Number(value);
    if (!Number.isFinite(bytes) || bytes < 0) {
      return "未知";
    }
    if (bytes < 1024) {
      return `${bytes} B`;
    }
    const units = ["KB", "MB", "GB", "TB"];
    let amount = bytes / 1024;
    let index = 0;
    while (amount >= 1024 && index < units.length - 1) {
      amount /= 1024;
      index++;
    }
    return `${amount >= 100 ? amount.toFixed(0) : amount.toFixed(1)} ${units[index]}`;
  }
})();