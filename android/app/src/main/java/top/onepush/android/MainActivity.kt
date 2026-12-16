package top.onepush.android

import android.Manifest
import android.annotation.SuppressLint
import android.content.Intent
import android.content.SharedPreferences
import android.graphics.Color
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.view.View
import android.view.inputmethod.EditorInfo
import android.webkit.CookieManager
import android.webkit.JavascriptInterface
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.addCallback
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.content.edit
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.isVisible
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONException
import org.json.JSONObject
import java.io.IOException

class MainActivity : ComponentActivity() {
    private lateinit var root: FrameLayout
    private val prefs by lazy { onePrefs }
    private val cookies by lazy { CookieManager.getInstance() }
    private val http = OkHttpClient.Builder().followRedirects(false).build()
    private var checkServer: Job? = null
    private var page: WebView? = null
    private var upload: ValueCallback<Array<Uri>>? = null
    private val pushListener = SharedPreferences.OnSharedPreferenceChangeListener { _, key ->
        if (key == "cookie" || key == "push") refreshPush()
    }

    private val chooseFile = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) {
        upload?.onReceiveValue(WebChromeClient.FileChooserParams.parseResult(it.resultCode, it.data))
        upload = null
    }
    private val notifications = registerForActivityResult(ActivityResultContracts.RequestPermission()) {
        setPush(it)
    }

    @Suppress("DEPRECATION")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WindowCompat.setDecorFitsSystemWindows(window, false)
        if (Build.VERSION.SDK_INT >= 29) {
            window.isNavigationBarContrastEnforced = false
            window.isStatusBarContrastEnforced = false
        }
        root = FrameLayout(this)
        setContentView(root)
        prefs.registerOnSharedPreferenceChangeListener(pushListener)
        ViewCompat.setOnApplyWindowInsetsListener(root) { view, insets ->
            val bars = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout())
            val ime = insets.getInsets(WindowInsetsCompat.Type.ime()).bottom
            view.setPadding(bars.left, bars.top, bars.right, maxOf(ime, bars.bottom))
            WindowInsetsCompat.CONSUMED
        }
        onBackPressedDispatcher.addCallback(this) {
            val web = page
            if (web != null) {
                web.evaluateJavascript("window.__oneNativeBack?.()") { if (it != "true") moveTaskToBack(true) }
            } else if (prefs.contains("server") && root.findViewById<EditText>(R.id.address).isVisible) {
                loadPage()
            } else {
                finish()
            }
        }
        if (prefs.contains("server")) loadPage() else showServer()
    }

    private fun showServer(retry: Boolean = false) {
        clearPage()
        themeBars(false, Color.BLACK)
        layoutInflater.inflate(R.layout.server, root)
        findViewById<View>(R.id.logo).clipToOutline = true
        val address = findViewById<EditText>(R.id.address)
        val connect = findViewById<Button>(R.id.connect)
        val change = findViewById<Button>(R.id.switchServer)
        val formW = minOf((360 * resources.displayMetrics.density).toInt(), resources.displayMetrics.widthPixels - (48 * resources.displayMetrics.density).toInt())
        address.layoutParams.width = formW
        connect.layoutParams.width = formW
        address.setText(prefs.getString("server", ""))
        address.isVisible = !retry
        change.isVisible = retry
        change.setOnClickListener { showServer() }
        if (retry) connect.text = "重新连接"
        address.setOnEditorActionListener { _, action, _ ->
            action == EditorInfo.IME_ACTION_GO && connect.performClick()
        }
        connect.setOnClickListener {
            val text = address.text.toString().trim()
            val url = (if ("://" in text) text else "https://$text").toHttpUrlOrNull()
            if (url == null || url.username.isNotEmpty() || url.password.isNotEmpty() ||
                url.encodedPath != "/" || url.query != null || url.fragment != null) {
                address.error = "请输入服务器地址"
                return@setOnClickListener
            }
            val server = url.toString().removeSuffix("/")
            connect.isEnabled = false
            address.isEnabled = false
            checkServer = lifecycleScope.launch {
                if (withContext(Dispatchers.IO) { healthy(server) }) {
                    if (server != prefs.getString("server", null)) {
                        stopPush()
                        manager.cancelAll()
                        prefs.edit {
                            clear()
                            putString("server", server)
                        }
                    }
                    WindowCompat.getInsetsController(window, root).hide(WindowInsetsCompat.Type.ime())
                    loadPage()
                } else {
                    address.isEnabled = true
                    connect.isEnabled = true
                    Toast.makeText(this@MainActivity, "无法连接服务器", Toast.LENGTH_SHORT).show()
                }
            }
        }
    }

    private fun healthy(server: String): Boolean {
        val request = Request.Builder().url("$server/healthz").build()
        return try {
            http.newCall(request).execute().use { it.isSuccessful && JSONObject(it.body!!.string()).getBoolean("ok") }
        } catch (_: IOException) {
            false
        } catch (_: JSONException) {
            false
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    @Suppress("DEPRECATION")
    private fun loadPage() {
        clearPage()
        val server = prefs.getString("server", null)!!
        val web = WebView(this)
        page = web
        web.setBackgroundColor(Color.BLACK)
        web.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            databaseEnabled = true
            textZoom = 100
            setSupportZoom(false)
            allowFileAccess = false
        }
        cookies.setAcceptCookie(true)
        cookies.setAcceptThirdPartyCookies(web, true)
        web.addJavascriptInterface(Bridge(web, server), "OneAndroid")
        web.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                val url = request.url
                if (request.isForMainFrame && url.scheme in listOf("http", "https")) {
                    if ("${url.scheme}://${url.authority}" == server && url.path == "/") return false
                    startActivity(Intent(Intent.ACTION_VIEW, url))
                }
                return true
            }

            override fun onReceivedError(view: WebView, request: WebResourceRequest, error: WebResourceError) {
                if (request.isForMainFrame && page === view) showServer(retry = true)
            }

            override fun onReceivedHttpError(view: WebView, request: WebResourceRequest, error: WebResourceResponse) {
                if (request.isForMainFrame && page === view) showServer(retry = true)
            }
        }
        web.webChromeClient = object : WebChromeClient() {
            override fun onShowFileChooser(view: WebView, callback: ValueCallback<Array<Uri>>, params: FileChooserParams): Boolean {
                upload?.onReceiveValue(null)
                upload = callback
                chooseFile.launch(params.createIntent())
                return true
            }
        }
        root.addView(web)
        web.loadUrl("$server/")
    }

    private fun clearPage() {
        checkServer?.cancel()
        http.dispatcher.cancelAll()
        root.removeAllViews()
        page?.destroy()
        page = null
    }

    private fun themeBars(light: Boolean, color: Int) {
        root.setBackgroundColor(color)
        WindowCompat.getInsetsController(window, root).apply {
            isAppearanceLightStatusBars = light
            isAppearanceLightNavigationBars = light
        }
    }

    private inner class Bridge(val web: WebView, val server: String) {
        private fun update(action: () -> Unit) = runOnUiThread { if (page === web) action() }

        @JavascriptInterface fun onThemeChanged(theme: String, topCol: String) = update {
            themeBars(theme == "light", Color.parseColor(topCol))
        }
        @JavascriptInterface fun openServerConfig() = update { showServer() }
        @JavascriptInterface fun isPushEnabled() = pushEnabled()
        @JavascriptInterface fun togglePush() = update {
            when {
                pushEnabled() -> setPush(false)
                Build.VERSION.SDK_INT >= 33 && !notificationsAllowed() -> notifications.launch(Manifest.permission.POST_NOTIFICATIONS)
                !notificationsAllowed() -> startActivity(Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, packageName))
                else -> setPush(true)
            }
        }
        @JavascriptInterface fun onAuthStateChanged(loggedIn: Boolean) = update {
            lifecycleScope.launch(Dispatchers.IO) { cookies.flush() }
            val session = if (loggedIn) {
                cookies.getCookie(server)?.split(';')?.map { it.trim() }?.firstOrNull { it.startsWith("one_session=") }
            } else null
            if (session != prefs.getString("cookie", null)) {
                stopPush()
                manager.cancelAll()
                prefs.edit {
                    putString("cookie", session)
                    remove("lastSeenId")
                    remove("lastSeenCreatedAt")
                }
            }
            if (loggedIn) {
                if (lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED) && pushEnabled()) startPush()
                openTarget()
            }
        }
    }

    private fun setPush(enabled: Boolean) {
        prefs.edit { putBoolean("push", enabled) }
        if (pushEnabled()) startPush() else stopPush()
    }

    private fun refreshPush() {
        page?.evaluateJavascript("window.__oneNativePushStateChanged?.()", null)
    }

    override fun onResume() {
        super.onResume()
        if (pushEnabled()) startPush() else stopPush()
        refreshPush()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        if (page == null && prefs.contains("server")) loadPage()
        else openTarget()
    }

    private fun openTarget() {
        val channel = intent.getStringExtra("channel") ?: return
        val clickId = intent.getStringExtra("clickId")
        page?.evaluateJavascript("window.__oneNativeOpenTarget?.(${JSONObject.quote(channel)}, ${JSONObject.quote(clickId)})", null)
        intent.removeExtra("channel")
    }

    override fun onDestroy() {
        prefs.unregisterOnSharedPreferenceChangeListener(pushListener)
        clearPage()
        super.onDestroy()
    }
}
