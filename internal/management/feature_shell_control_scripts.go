package management

const templateScriptControls = `        // Custom Select: shared open/close + viewport-aware placement.
        // A menu that would overflow the bottom of the viewport flips above its
        // trigger and is clamped to the space actually available.
        function toggleCustomSelectMenu(wrapperId, menuId) {
            const wrapper = document.getElementById(wrapperId);
            const menu = document.getElementById(menuId);
            if (!wrapper || !menu) return;
            const isOpen = !menu.hidden;
            menu.hidden = isOpen;
            wrapper.classList.toggle("open", !isOpen);
            if (!isOpen) positionCustomSelectMenu(wrapper, menu);
        }

        function positionCustomSelectMenu(wrapper, menu) {
            wrapper.classList.remove("drop-up");
            menu.style.maxHeight = "";
            const trigger = wrapper.querySelector(".custom-select-trigger");
            if (!trigger) return;
            const rect = trigger.getBoundingClientRect();
            const boundary = customSelectBoundary(trigger);
            const edgeGap = 8;
            const spaceBelow = boundary.bottom - rect.bottom - edgeGap;
            const spaceAbove = rect.top - boundary.top - edgeGap;
            const naturalHeight = menu.scrollHeight;
            const dropUp = naturalHeight > spaceBelow && spaceAbove > spaceBelow;
            if (dropUp) wrapper.classList.add("drop-up");
            const available = Math.max(dropUp ? spaceAbove : spaceBelow, 48);
            if (naturalHeight > available) menu.style.maxHeight = available + "px";
        }

        // Nearest clipping rect: viewport intersected with every scroll container
        // above the trigger, so flipped menus never hide behind a panel edge.
        function customSelectBoundary(trigger) {
            const viewportHeight = window.innerHeight || document.documentElement.clientHeight;
            const boundary = { top: 0, bottom: viewportHeight };
            let node = trigger.parentElement;
            while (node && node !== document.body && node !== document.documentElement) {
                const overflowY = window.getComputedStyle(node).overflowY;
                if (overflowY !== "visible" && node.clientHeight > 0) {
                    const box = node.getBoundingClientRect();
                    boundary.top = Math.max(boundary.top, box.top);
                    boundary.bottom = Math.min(boundary.bottom, box.bottom);
                }
                node = node.parentElement;
            }
            return boundary;
        }

        function repositionOpenCustomSelects() {
            document.querySelectorAll(".custom-select-wrapper.open").forEach(wrapper => {
                const menu = wrapper.querySelector(".custom-select-options");
                if (menu && !menu.hidden) positionCustomSelectMenu(wrapper, menu);
            });
        }

        function handleCustomSelectViewportChange(event) {
            const target = event && event.target;
            if (target && target.nodeType === 1 && target.closest(".custom-select-options")) return;
            repositionOpenCustomSelects();
        }

        // Custom Select: Model Selector Dropdown
        const MODEL_SELECT_STORAGE_KEY = "agp_selected_model";
        const DEFAULT_SELECTED_MODEL = "gemini-3.8-flash";

        var stripModelThinkingSuffix = typeof stripModelThinkingSuffix === "function" ? stripModelThinkingSuffix : function(modelId) {
            let s = String(modelId || "").trim();
            if (!s) return "";
            while (true) {
                const prev = s;
                s = s.replace(/\([^)]*\)$/, "").trim();
                s = s.replace(/-(?:thinking|minimal|xhigh|high|medium|low|max|none)$/i, "").trim();
                if (!s) return prev;
                if (s === prev) break;
            }
            return s;
        };
        function getSavedSelectedModel() {
            try {
                if (typeof localStorage !== "undefined") {
                    const saved = localStorage.getItem(MODEL_SELECT_STORAGE_KEY);
                    if (saved && String(saved).trim()) {
                        return String(saved).trim();
                    }
                }
            } catch (_) {}
            return "";
        }

        function saveSelectedModel(modelId) {
            const clean = String(modelId || "").trim();
            if (!clean) return;
            try {
                if (typeof localStorage !== "undefined") {
                    localStorage.setItem(MODEL_SELECT_STORAGE_KEY, clean);
                }
            } catch (_) {}
        }

        function applySelectedModelToDom(modelId) {
            const raw = String(modelId || "").trim();
            const clean = (raw ? (stripModelThinkingSuffix(raw) || raw) : "") || DEFAULT_SELECTED_MODEL;
            const modelInput = document.getElementById("modelSelect");
            if (modelInput) modelInput.value = clean;

            const menu = document.getElementById("customModelSelectMenu");
            if (menu && typeof menu.querySelectorAll === "function") {
                menu.querySelectorAll(".custom-select-option").forEach(opt => {
                    const isSelected = opt.getAttribute("data-value") === clean;
                    opt.classList.toggle("selected", isSelected);
                    opt.setAttribute("aria-selected", isSelected ? "true" : "false");
                });
            }

            updateCustomModelSelectDisplay();
            return clean;
        }

        function restoreSavedModelSelection() {
            const savedModel = getSavedSelectedModel();
            if (!savedModel) return;
            applySelectedModelToDom(savedModel);
        }

        function toggleCustomModelSelect(event) {
            if (event) event.stopPropagation();
            closeAllCustomSelects("customModelSelect");
            toggleCustomSelectMenu("customModelSelect", "customModelSelectMenu");
        }

        function selectModel(modelId, event) {
            if (event) {
                event.stopPropagation();
            }
            const applied = applySelectedModelToDom(modelId);
            saveSelectedModel(applied);
            closeAllCustomSelects();
            renderDashboard();
        }

        function normalizeModelKey(modelId) {
            return String(modelId || "").trim().toLowerCase();
        }

        function isModelExcluded(modelId) {
            const target = normalizeModelKey(modelId);
            if (!target || typeof dynamicConfig === "undefined" || !dynamicConfig || !Array.isArray(dynamicConfig.excluded_models)) {
                return false;
            }
            const targetBase = normalizeModelKey(stripModelThinkingSuffix(target));
            const isPureTarget = Boolean(targetBase) && targetBase === target;
            return dynamicConfig.excluded_models.some(m => {
                const entry = normalizeModelKey(m);
                if (!entry) return false;
                if (entry === target) return true;
                const entryBase = normalizeModelKey(stripModelThinkingSuffix(entry));
                if (isPureTarget) return entryBase === target;
                return entryBase === entry && targetBase === entry;
            });
        }

        function buildModelExcludeButtonHTML(modelId, excluded) {
            const label = t(excluded ? "btnExcludedModel" : "btnExcludeModel");
            const title = t(excluded ? "restoreModelTitle" : "excludeModelTitle");
            const safeModel = escapeHTML(modelId);
            return "<button type=\"button\" class=\"model-exclude-btn" + (excluded ? " is-excluded" : "") + "\" " +
                "data-model=\"" + safeModel + "\" aria-pressed=\"" + (excluded ? "true" : "false") + "\" " +
                "aria-label=\"" + escapeHTML(title) + "\" title=\"" + escapeHTML(title) + "\" " +
                "onclick=\"toggleModelExcluded('', this, event)\">" +
                "<svg width=\"11\" height=\"11\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2.2\">" +
                "<circle cx=\"12\" cy=\"12\" r=\"9\"></circle><line x1=\"5.6\" y1=\"5.6\" x2=\"18.4\" y2=\"18.4\"></line></svg>" +
                "<span>" + escapeHTML(label) + "</span>" +
                "</button>";
        }

        function syncModelExclusionDropdownUI() {
            const menu = document.getElementById("customModelSelectMenu");
            if (menu && typeof menu.querySelectorAll === "function") {
                menu.querySelectorAll(".custom-select-option").forEach(opt => {
                    const modelId = opt.getAttribute("data-value") || "";
                    const excluded = isModelExcluded(modelId);
                    opt.classList.toggle("is-excluded", excluded);
                    const btn = opt.querySelector(".model-exclude-btn");
                    if (btn) {
                        btn.classList.toggle("is-excluded", excluded);
                        btn.setAttribute("aria-pressed", excluded ? "true" : "false");
                        const title = t(excluded ? "restoreModelTitle" : "excludeModelTitle");
                        btn.setAttribute("title", title);
                        btn.setAttribute("aria-label", title);
                        const span = btn.querySelector("span");
                        if (span) span.textContent = t(excluded ? "btnExcludedModel" : "btnExcludeModel");
                    }
                });
            }
            const modelInput = document.getElementById("modelSelect");
            const activeModel = (modelInput && modelInput.value) || DEFAULT_SELECTED_MODEL;
            const pill = document.getElementById("customModelExcludedPill");
            if (pill) {
                const excluded = isModelExcluded(activeModel);
                pill.hidden = !excluded;
                pill.textContent = t("btnExcludedModel");
                if (typeof pill.setAttribute === "function") {
                    pill.setAttribute("title", t("excludedModelBadgeTitle"));
                }
            }
        }

        async function toggleModelExcluded(modelId, button, event) {
            if (event) event.stopPropagation();
            const rawModel = modelId || (button && typeof button.getAttribute === "function" ? button.getAttribute("data-model") : "");
            const cleanModel = normalizeModelKey(rawModel);
            if (!cleanModel || (typeof isAuthBlocked !== "undefined" && isAuthBlocked)) return;
            const nextExcluded = !isModelExcluded(cleanModel);
            if (button) button.disabled = true;
            try {
                const res = await apiFetch(EXCLUDED_MODELS_PATH, {
                    method: "POST",
                    body: JSON.stringify({ model: cleanModel, excluded: nextExcluded })
                });
                if (!dynamicConfig || typeof dynamicConfig !== "object") {
                    dynamicConfig = {};
                }
                dynamicConfig.excluded_models = Array.isArray(res && res.excluded_models) ? res.excluded_models : [];
                syncModelExclusionDropdownUI();
                if (typeof renderDashboard === "function") renderDashboard();
                if (typeof showToast === "function") {
                    showToast(t(nextExcluded ? "modelExcludedToast" : "modelRestoredToast") + ": " + cleanModel, "success");
                }
            } catch (err) {
                if (typeof showToast === "function") showToast(err.message, "error");
            } finally {
                if (button) button.disabled = false;
            }
        }

        function updateCustomModelSelectDisplay() {
            const modelInput = document.getElementById("modelSelect");
            const modelId = (modelInput && modelInput.value) || DEFAULT_SELECTED_MODEL;
            const pool = resolveModelPool(modelId);
            const badge = document.getElementById("customModelSelectBadge");
            const label = document.getElementById("customModelSelectLabel");

            if (badge) {
                badge.className = "model-pool-badge " + (pool === "claude_gpt" ? "badge-claude" : "badge-gemini");
                badge.textContent = pool === "claude_gpt" ? (t("badgeClaudeGPT") || "Claude/GPT") : (t("badgeGemini") || "Gemini");
            }
            if (label) {
                label.textContent = modelId;
            }
            if (typeof syncModelExclusionDropdownUI === "function") {
                syncModelExclusionDropdownUI();
            }
        }

        function aggregateModelCatalog(models) {
            if (!Array.isArray(models) || models.length === 0) return [];
            const groups = [];
            const byKey = Object.create(null);
            models.forEach(m => {
                const rawId = String((m && m.id) || "").trim();
                if (!rawId) return;
                const baseId = stripModelThinkingSuffix(rawId) || rawId;
                const pool = (m && m.quota_pool) || (typeof resolveModelPool === "function" ? resolveModelPool(rawId) : "gemini");
                const key = pool + "::" + normalizeModelKey(baseId);
                let entry = byKey[key];
                if (!entry) {
                    entry = {
                        id: baseId,
                        quota_pool: pool,
                        variants: []
                    };
                    byKey[key] = entry;
                    groups.push(entry);
                }
                if (entry.variants.indexOf(rawId) < 0) {
                    entry.variants.push(rawId);
                }
            });
            return groups;
        }

        function updateModelDropdownFromSnapshot(models) {
            if (!Array.isArray(models) || models.length === 0) return;
            window.cpaAvailableModels = models;
            populateWarmupModelDropdowns(models);
            const menu = document.getElementById("customModelSelectMenu");
            if (!menu) return;

            const aggregatedModels = aggregateModelCatalog(models);
            if (aggregatedModels.length === 0) return;

            const geminiModels = [];
            const claudeModels = [];
            aggregatedModels.forEach(m => {
                const p = m.quota_pool || resolveModelPool(m.id);
                if (p === "claude_gpt") claudeModels.push(m);
                else geminiModels.push(m);
            });

            const modelInput = document.getElementById("modelSelect");
            const savedModel = getSavedSelectedModel();
            const rawCurrent = savedModel || (modelInput && modelInput.value) || DEFAULT_SELECTED_MODEL;
            let currentModel = stripModelThinkingSuffix(rawCurrent) || rawCurrent;
            if (!aggregatedModels.some(m => m && m.id === currentModel)) {
                currentModel = aggregatedModels.some(m => m && m.id === DEFAULT_SELECTED_MODEL)
                    ? DEFAULT_SELECTED_MODEL
                    : aggregatedModels[0].id;
            }
            if (savedModel && savedModel !== currentModel) {
                saveSelectedModel(currentModel);
            }
            if (modelInput) modelInput.value = currentModel;
            let html = "";

            function renderGroup(titleKey, fallbackTitle, groupModels, poolClass, poolBadgeText) {
                if (groupModels.length === 0) return;
                html += "<div class=\"model-select-group-header\" data-i18n=\"" + titleKey + "\">" + escapeHTML(t(titleKey) || fallbackTitle) + "</div>";
                groupModels.forEach(m => {
                    const isSelected = m.id === currentModel;
                    const isExcluded = isModelExcluded(m.id);
                    html += "<div class=\"custom-select-option" + (isSelected ? " selected" : "") + (isExcluded ? " is-excluded" : "") + "\" data-value=\"" + escapeHTML(m.id) + "\" data-pool=\"" + escapeHTML(m.quota_pool || "") + "\" onclick=\"selectModel('" + escapeHTML(m.id) + "', event)\" role=\"option\" aria-selected=\"" + isSelected + "\">" +
                        "<span class=\"model-pool-badge " + poolClass + "\">" + escapeHTML(poolBadgeText) + "</span>" +
                        "<span class=\"model-option-name\">" + escapeHTML(m.id) + "</span>" +
                        "<span class=\"custom-select-check\"><svg width=\"14\" height=\"14\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2.5\"><polyline points=\"20 6 9 17 4 12\"></polyline></svg></span>" +
                        buildModelExcludeButtonHTML(m.id, isExcluded) +
                    "</div>";
                });
            }

            renderGroup("poolGemini", "Gemini 额度池", geminiModels, "badge-gemini", t("badgeGemini") || "Gemini");
            renderGroup("poolClaudeGPT", "Claude & GPT 额度池", claudeModels, "badge-claude", t("badgeClaudeGPT") || "Claude/GPT");

            menu.innerHTML = html;
            updateCustomModelSelectDisplay();
        }
        function populateWarmupModelDropdowns(models) {
            if (!Array.isArray(models) || models.length === 0) return;
            window.cpaAvailableModels = models;

            const aggregatedModels = aggregateModelCatalog(models);
            const geminiModels = [];
            const claudeModels = [];
            aggregatedModels.forEach(m => {
                const p = m.quota_pool || resolveModelPool(m.id);
                if (p === "gemini") {
                    geminiModels.push(m);
                } else if (p === "claude_gpt") {
                    claudeModels.push(m);
                }
            });

            function populateWarmupPoolSelect(selectId, menuId, poolModels, configuredVal, selectFnName, updateFn) {
                const select = document.getElementById(selectId);
                const menu = document.getElementById(menuId);
                if (!select || !menu || poolModels.length === 0) return;
                const candidateVal = configuredVal || select.value || poolModels[0].variants[0] || poolModels[0].id;
                const candidateBase = normalizeModelKey(stripModelThinkingSuffix(candidateVal));

                function pickRepresentativeValue(group) {
                    if (group.variants.indexOf(candidateVal) >= 0) {
                        return candidateVal;
                    }
                    if (group.variants.indexOf(group.id) >= 0) {
                        return group.id;
                    }
                    return group.variants[0] || group.id;
                }

                const matchedGroup = poolModels.find(g => g.variants.indexOf(candidateVal) >= 0)
                    || poolModels.find(g => normalizeModelKey(g.id) === candidateBase)
                    || poolModels[0];
                const currentVal = pickRepresentativeValue(matchedGroup);

                let selHtml = "";
                let menuHtml = "";
                poolModels.forEach(g => {
                    const optVal = pickRepresentativeValue(g);
                    const isSel = optVal === currentVal;
                    selHtml += "<option value=\"" + escapeHTML(optVal) + "\"" + (isSel ? " selected" : "") + ">" + escapeHTML(g.id) + "</option>";
                    menuHtml += "<div class=\"custom-select-option" + (isSel ? " selected" : "") + "\" data-value=\"" + escapeHTML(optVal) + "\" onclick=\"" + selectFnName + "('" + escapeHTML(optVal) + "', event)\" role=\"option\" aria-selected=\"" + isSel + "\">" +
                        "<span>" + escapeHTML(g.id) + "</span>" +
                        "<span class=\"custom-select-check\"><svg width=\"14\" height=\"14\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2.5\"><polyline points=\"20 6 9 17 4 12\"></polyline></svg></span>" +
                        "</div>";
                });
                select.innerHTML = selHtml;
                select.value = currentVal;
                menu.innerHTML = menuHtml;
                updateFn();
            }

            populateWarmupPoolSelect(
                "cfgWarmupGeminiModelSelect",
                "customWarmupGeminiMenu",
                geminiModels,
                dynamicConfig && dynamicConfig.warmup && dynamicConfig.warmup.gemini_model,
                "selectWarmupGeminiOption",
                updateCustomWarmupGeminiDisplay
            );
            populateWarmupPoolSelect(
                "cfgWarmupClaudeModelSelect",
                "customWarmupClaudeMenu",
                claudeModels,
                dynamicConfig && dynamicConfig.warmup && dynamicConfig.warmup.claude_model,
                "selectWarmupClaudeOption",
                updateCustomWarmupClaudeDisplay
            );
        }


        // Compatibility wrappers
        function toggleCustomSelect(event) {
            toggleCustomModelSelect(event);
        }
        function selectModelGroup(value, event) {
            let model = "gemini-3.8-flash";
            if (value === "claude_gpt") model = "claude-sonnet-5-5";
            selectModel(model, event);
        }
        function updateCustomSelectDisplay() {
            updateCustomModelSelectDisplay();
        }
        // Custom Select: Config Interval
        function toggleCustomIntervalSelect(event) {
            if (event) event.stopPropagation();
            closeAllCustomSelects("customIntervalSelect");
            toggleCustomSelectMenu("customIntervalSelect", "customIntervalMenu");
        }

        function selectIntervalOption(value, event) {
            if (event) event.stopPropagation();
            const select = document.getElementById("cfgIntervalSelect");
            if (select) select.value = value;

            const menu = document.getElementById("customIntervalMenu");
            if (menu) {
                menu.querySelectorAll(".custom-select-option").forEach(opt => {
                    const isSelected = opt.getAttribute("data-value") === value;
                    opt.classList.toggle("selected", isSelected);
                });
            }

            updateCustomIntervalDisplay();
            onIntervalSelectChange();
            closeAllCustomSelects();
            updateSaveButtonState();
        }

        function updateCustomIntervalDisplay() {
            const select = document.getElementById("cfgIntervalSelect");
            const label = document.getElementById("customIntervalLabel");
            if (select && label) {
                const selectedOpt = select.options[select.selectedIndex];
                if (selectedOpt) {
                    const key = selectedOpt.getAttribute("data-i18n");
                    label.textContent = key ? t(key) : (selectedOpt.text || selectedOpt.value);
                }
            }
            const menu = document.getElementById("customIntervalMenu");
            if (menu && select) {
                menu.querySelectorAll(".custom-select-option").forEach(opt => {
                    const isSelected = opt.getAttribute("data-value") === select.value;
                    opt.classList.toggle("selected", isSelected);
                });
            }
        }
        // Custom Select: Warmup Gemini Model
        function toggleCustomWarmupGeminiSelect(event) {
            if (event) event.stopPropagation();
            closeAllCustomSelects("customWarmupGeminiModelSelect");
            toggleCustomSelectMenu("customWarmupGeminiModelSelect", "customWarmupGeminiMenu");
        }

        function selectWarmupGeminiOption(value, event) {
            if (event) event.stopPropagation();
            const select = document.getElementById("cfgWarmupGeminiModelSelect");
            if (select) select.value = value;
            updateCustomWarmupGeminiDisplay();
            closeAllCustomSelects();
            updateSaveButtonState();
        }

        function updateCustomWarmupGeminiDisplay() {
            const select = document.getElementById("cfgWarmupGeminiModelSelect");
            const label = document.getElementById("customWarmupGeminiLabel");
            if (select && label) {
                const selectedOpt = select.options && select.options[select.selectedIndex];
                if (selectedOpt) {
                    label.textContent = selectedOpt.text || stripModelThinkingSuffix(selectedOpt.value) || selectedOpt.value;
                } else if (select.value) {
                    label.textContent = stripModelThinkingSuffix(select.value) || select.value;
                }
            }
            const menu = document.getElementById("customWarmupGeminiMenu");
            if (menu && select) {
                menu.querySelectorAll(".custom-select-option").forEach(opt => {
                    const isSelected = opt.getAttribute("data-value") === select.value;
                    opt.classList.toggle("selected", isSelected);
                });
            }
        }

        // Custom Select: Warmup Claude Model
        function toggleCustomWarmupClaudeSelect(event) {
            if (event) event.stopPropagation();
            closeAllCustomSelects("customWarmupClaudeModelSelect");
            toggleCustomSelectMenu("customWarmupClaudeModelSelect", "customWarmupClaudeMenu");
        }

        function selectWarmupClaudeOption(value, event) {
            if (event) event.stopPropagation();
            const select = document.getElementById("cfgWarmupClaudeModelSelect");
            if (select) select.value = value;
            updateCustomWarmupClaudeDisplay();
            closeAllCustomSelects();
            updateSaveButtonState();
        }

        function updateCustomWarmupClaudeDisplay() {
            const select = document.getElementById("cfgWarmupClaudeModelSelect");
            const label = document.getElementById("customWarmupClaudeLabel");
            if (select && label) {
                const selectedOpt = select.options && select.options[select.selectedIndex];
                if (selectedOpt) {
                    label.textContent = selectedOpt.text || stripModelThinkingSuffix(selectedOpt.value) || selectedOpt.value;
                } else if (select.value) {
                    label.textContent = stripModelThinkingSuffix(select.value) || select.value;
                }
            }
            const menu = document.getElementById("customWarmupClaudeMenu");
            if (menu && select) {
                menu.querySelectorAll(".custom-select-option").forEach(opt => {
                    const isSelected = opt.getAttribute("data-value") === select.value;
                    opt.classList.toggle("selected", isSelected);
                });
            }
        }


        function updateAllCustomSelectDisplays() {
            updateCustomSelectDisplay();
            if (typeof syncModelExclusionDropdownUI === "function") syncModelExclusionDropdownUI();
            updateCustomIntervalDisplay();
            updateCustomWarmupGeminiDisplay();
            updateCustomWarmupClaudeDisplay();
            if (typeof updateCustomPgFormatDisplay === "function") updateCustomPgFormatDisplay();
            if (typeof updatePromptGuardUILabels === "function") updatePromptGuardUILabels();
        }

        function closeAllCustomSelects(exceptId) {
            const list = [
                { wrap: "customModelSelect", menu: "customModelSelectMenu" },
                { wrap: "customIntervalSelect", menu: "customIntervalMenu" },
                { wrap: "customWarmupGeminiModelSelect", menu: "customWarmupGeminiMenu" },
                { wrap: "customWarmupClaudeModelSelect", menu: "customWarmupClaudeMenu" },
                { wrap: "customPgFormatSelect", menu: "customPgFormatMenu" },
            ];
            list.forEach(item => {
                if (item.wrap !== exceptId) {
                    const w = document.getElementById(item.wrap);
                    const m = document.getElementById(item.menu);
                    if (w && m) {
                        m.hidden = true;
                        w.classList.remove("open");
                    }
                }
            });
        }

        document.addEventListener("click", () => {
            closeAllCustomSelects();
        });
        window.addEventListener("resize", handleCustomSelectViewportChange);
        document.addEventListener("scroll", handleCustomSelectViewportChange, true);

        function switchTab(tabId) {
            activeTab = tabId;
            document.querySelectorAll(".tab").forEach(tab => {
                tab.classList.toggle("active", tab.dataset.tab === tabId);
            });
            document.getElementById("panelOverview").hidden = tabId !== "overview";
            document.getElementById("panelHistory").hidden = tabId !== "history";
            document.getElementById("panelDiagnostics").hidden = tabId !== "diagnostics";
            document.getElementById("panelConfig").hidden = tabId !== "config";
            document.getElementById("panelHelp").hidden = tabId !== "help";
            if (tabId !== "overview" && typeof resetAutoScheduleLoading === "function") {
                resetAutoScheduleLoading({ skipRender: true });
            }
            if (isAuthBlocked) return;
            if (tabId === "history" && typeof fetchRequestHistory === "function") fetchRequestHistory({ reset: true });
            if (tabId === "diagnostics") fetchDiagnostics();
            if (tabId === "config") fetchDynamicConfig();
            if (tabId === "overview") refreshDashboard({ withSync: true, silent: true });
        }

        function getAuthHeader() {
            const headers = { "Content-Type": "application/json" };
            const key = getManagementKey();
            if (key) {
                headers["Authorization"] = "Bearer " + key;
                headers["X-Management-Key"] = key;
            }
            return headers;
        }

        async function apiFetch(path, options) {
            if (isAuthBlocked) {
                openKeyModal();
                throw new Error(currentLang === "zh-CN" ? "需要 CPA 管理密钥进行认证 (401 Unauthorized)" : "Management Key required (401 Unauthorized)");
            }
            const resp = await fetch(path, {
                ...(options || {}),
                headers: { ...getAuthHeader(), ...((options && options.headers) || {}) }
            });
            if (resp.status === 401) {
                isAuthBlocked = true;
                if (dashboardRefreshInterval) {
                    clearInterval(dashboardRefreshInterval);
                    dashboardRefreshInterval = null;
                }
                openKeyModal();
                throw new Error(currentLang === "zh-CN" ? "需要 CPA 管理密钥进行认证 (401 Unauthorized)" : "Management Key required (401 Unauthorized)");
            }
            if (resp.status === 403) {
                const text = await resp.text();
                if (text.indexOf("banned") >= 0 || text.indexOf("IP") >= 0) {
                    if (dashboardRefreshInterval) {
                        clearInterval(dashboardRefreshInterval);
                        dashboardRefreshInterval = null;
                    }
                }
                throw new Error(text || resp.statusText);
            }
            isAuthBlocked = false;
            const text = await resp.text();
            if (!resp.ok) {
                let errMessage = text || resp.statusText;
                try {
                    const parsed = JSON.parse(text);
                    if (parsed.error) errMessage = parsed.error;
                } catch (_) {}
                throw new Error(errMessage);
            }
            return text ? JSON.parse(text) : {};
        }

`
