package management

const templateScriptBoot = `        // Initialize application with deterministic dependency ordering and auth circuit-breaker
        async function initializeApp() {
            restoreSavedModelSelection();
            applyLanguage();
            if (isAuthBlocked) {
                openKeyModal();
                return;
            }
            await fetchDynamicConfig();
            if (isAuthBlocked) return;
            await fetchScheduleConfig();
            if (isAuthBlocked) return;
            await refreshDashboard({ withSync: true, silent: true });
            if (countdownInterval) clearInterval(countdownInterval);
            countdownInterval = setInterval(updateAllCountdowns, 1000);
            if (!isAuthBlocked) {
                if (dashboardRefreshInterval) clearInterval(dashboardRefreshInterval);
                dashboardRefreshInterval = setInterval(refreshOverviewSilently, 15000);
                if (typeof historyRefreshInterval !== "undefined" && historyRefreshInterval) clearInterval(historyRefreshInterval);
                historyRefreshInterval = setInterval(refreshHistorySilently, 15000);
            }
        }
        if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
            document.addEventListener("visibilitychange", function() {
                if (!document.hidden && activeTab === "overview" && !isAuthBlocked) {
                    if (typeof checkAutoScheduleReady === "function") checkAutoScheduleReady();
                    if (typeof refreshOverviewSilently === "function") refreshOverviewSilently();
                } else if (!document.hidden && activeTab === "history" && !isAuthBlocked) {
                    if (typeof refreshHistorySilently === "function") refreshHistorySilently();
                }
            });
        }
        initializeApp();
    </script>
`
