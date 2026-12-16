package top.onepush.android

import android.content.Context
import android.util.Log
import androidx.core.content.edit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.cancel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import org.json.JSONException
import org.json.JSONObject
import java.io.IOException
import java.time.Instant
import java.util.concurrent.TimeUnit

private class SessionExpired : IOException()

internal class PushFeed(private val context: Context) {
    private val prefs = context.onePrefs
    private val server = prefs.getString("server", null)!!
    private val cookie = prefs.getString("cookie", null)!!
    private val scope = CoroutineScope(Dispatchers.IO)
    private val client = OkHttpClient.Builder().followRedirects(false)
        .readTimeout(45, TimeUnit.SECONDS).build()
    private val notifications = MessageNotifications(context, server, client)

    fun close() {
        scope.cancel()
        client.dispatcher.cancelAll()
    }

    fun start(stream: Boolean, finished: () -> Unit) {
        scope.launch {
            coroutineScope { receive(stream) }
            withContext(Dispatchers.Main) { finished() }
        }
    }

    private suspend fun CoroutineScope.receive(stream: Boolean) {
        var backoff = 2L
        var polling = !stream
        do {
            try {
                if (polling) {
                    catchUp()
                    if (!stream) break
                    delay(15_000)
                } else {
                    get("events").use { response ->
                        if (response.code == 404) {
                            polling = true
                            return@use
                        }
                        if (response.header("Content-Type")?.substringBefore(';') != "text/event-stream") {
                            throw IOException("Expected event stream")
                        }
                        val snapshot = catchUp()
                        backoff = 2L
                        val source = response.body!!.source()
                        while (isActive) {
                            val line = source.readUtf8LineStrict()
                            if (!line.startsWith("data: ")) continue
                            val item = JSONObject(line.substring(6))
                            if (item.getString("id") !in snapshot) accept(item)
                        }
                    }
                }
                backoff = 2L
                continue
            } catch (_: SessionExpired) {
                withContext(Dispatchers.Main) {
                    if (prefs.getString("cookie", null) == cookie) prefs.edit { remove("cookie") }
                }
                break
            } catch (e: IOException) {
                if (isActive) Log.w("One", "Push connection interrupted", e)
            } catch (e: JSONException) {
                Log.e("One", "Invalid message", e)
            }
            if (!stream) break
            delay(backoff * 1000)
            backoff = if (backoff >= 8) 30 else backoff * 2
        } while (isActive)
    }

    private fun get(path: String): Response {
        val request = Request.Builder().url("$server/api/$path")
            .header("Cookie", cookie)
            .header("Accept", if (path == "events") "text/event-stream" else "application/json")
            .build()
        val response = client.newCall(request).execute()
        if (response.isSuccessful || (path == "events" && response.code == 404)) return response
        response.close()
        if (response.code == 401) throw SessionExpired()
        throw IOException("HTTP ${response.code}")
    }

    private suspend fun CoroutineScope.catchUp(): Set<String> {
        val data = get("messages").use { JSONObject(it.body!!.string()) }
        val messages = data.getJSONArray("messages")
        val muted = data.getJSONObject("muted_channels")
        val meta = data.getJSONObject("channel_meta")
        val ids = List(messages.length()) { messages.getJSONObject(it).getString("id") }
        val last = prefs.getString("lastSeenCreatedAt", null)
        if (last == null) {
            val newest = messages.optJSONObject(0)
            withContext(Dispatchers.Main) {
                prefs.edit {
                    putString("lastSeenId", ids.firstOrNull())
                    putString("lastSeenCreatedAt", newest?.getString("created_at") ?: Instant.EPOCH.toString())
                }
            }
            return ids.toSet()
        }

        // The API is newest first. A deleted cursor falls back to the server timestamp.
        val anchor = ids.indexOf(prefs.getString("lastSeenId", null))
        val until = if (anchor >= 0) anchor else ids.size
        val cutoff = Instant.parse(last)
        for (i in until - 1 downTo 0) {
            val msg = messages.getJSONObject(i)
            if (anchor < 0 && Instant.parse(msg.getString("created_at")) <= cutoff) continue
            val key = msg.optString("group").ifBlank { "默认频道" }
            val channel = meta.optJSONObject(key)
            msg.put("channel_id", key)
            msg.put("group", channel?.optString("display_name").orEmpty().ifBlank { key })
            msg.put("muted", muted.has(key))
            msg.put("icon", msg.optString("avatar").ifBlank { channel?.optString("avatar_url").orEmpty() }
                .ifBlank { "/api/avatar/${key.replace('/', '_')}.png" })
            msg.put("image", msg.optJSONArray("images")?.optString(0).orEmpty())
            accept(msg)
        }
        return ids.toSet()
    }

    private suspend fun CoroutineScope.accept(msg: JSONObject) {
        val id = msg.getString("id")
        val created = msg.getString("created_at")
        withContext(Dispatchers.Main) {
            if (!context.pushEnabled() || prefs.getString("cookie", null) != cookie) return@withContext
            if (!msg.getBoolean("muted")) notifications.show(this@accept, msg)
            prefs.edit {
                putString("lastSeenId", id)
                putString("lastSeenCreatedAt", created)
            }
        }
    }
}
